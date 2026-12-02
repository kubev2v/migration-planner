package v1alpha1

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"

	"github.com/google/uuid"

	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/api/server"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/handlers/v1alpha1/mappers"
	"github.com/kubev2v/migration-planner/internal/handlers/validator"
	"github.com/kubev2v/migration-planner/internal/service"
	svcmappers "github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/internal/util"
	"github.com/kubev2v/migration-planner/pkg/log"
)

type rvtoolsUploadFailure struct {
	message    string
	badRequest bool
}

// CheckAssessmentName (HEAD /api/v2/assessments)
func (h *ServiceHandler) CheckAssessmentName(ctx context.Context, request server.CheckAssessmentNameRequestObject) (server.CheckAssessmentNameResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("check_assessment_name").
		Build()

	if err := validator.ValidateName(request.Params.Name); err != nil {
		logger.Error(err).WithString("step", "validate_name").Log()
		return server.CheckAssessmentName400JSONResponse{}, nil
	}

	assessments, err := h.assessmentSrv.ListAssessments(ctx, service.NewAssessmentFilter().WithName(request.Params.Name))
	if err != nil {
		logger.Error(err).Log()
		return server.CheckAssessmentName500JSONResponse{}, nil
	}

	if len(assessments) > 0 {
		return server.CheckAssessmentName409JSONResponse{}, nil
	}

	transactions, err := h.transactionSrv.List(ctx, service.NewAssessmentTransactionFilter().ByAssessmentName(request.Params.Name))
	if err != nil {
		logger.Error(err).Log()
		return server.CheckAssessmentName500JSONResponse{}, nil
	}

	if len(transactions) > 0 {
		return server.CheckAssessmentName409JSONResponse{}, nil
	}

	return server.CheckAssessmentName200Response{}, nil
}

// CreateRVToolsAssessmentV2 (POST /api/v2/assessments/rvtools)
func (h *ServiceHandler) CreateRVToolsAssessmentV2(ctx context.Context, request server.CreateRVToolsAssessmentV2RequestObject) (server.CreateRVToolsAssessmentV2ResponseObject, error) {
	logger := log.NewDebugLogger("job_handler").
		WithContext(ctx).
		Operation("create_rvtools_assessment").
		Build()

	user := auth.MustHaveUser(ctx)
	logger.Step("extract_user").WithString("org_id", user.Organization).WithString("username", user.Username).Log()

	if request.Body == nil {
		logger.Error(fmt.Errorf("empty request body")).Log()
		return server.CreateRVToolsAssessmentV2400JSONResponse{Message: "empty body"}, nil
	}

	var name, filename, filepath string
	var fileSize int64
	canCleanup := true
	defer func() {
		if canCleanup && filepath != "" {
			_ = os.Remove(filepath)
		}
	}()

	for {
		part, err := request.Body.NextPart()
		if err != nil {
			if err == io.EOF {
				break
			}
			logger.Error(err).WithString("step", "parse_multipart").Log()
			return server.CreateRVToolsAssessmentV2400JSONResponse{Message: "failed to parse form"}, nil
		}

		switch part.FormName() {
		case "name":
			nameBytes, err := io.ReadAll(io.LimitReader(part, 1024))
			_ = part.Close()
			if err != nil {
				logger.Error(err).WithString("step", "read_name").Log()
				return server.CreateRVToolsAssessmentV2400JSONResponse{Message: "failed to read name"}, nil
			}
			name = string(nameBytes)
		case "file":
			if filepath != "" {
				return server.CreateRVToolsAssessmentV2400JSONResponse{Message: "only one file is allowed"}, nil
			}
			var failure *rvtoolsUploadFailure
			filepath, filename, fileSize, failure = saveRVToolsFilePart(part, logger)
			if failure != nil {
				if failure.badRequest {
					return server.CreateRVToolsAssessmentV2400JSONResponse{Message: failure.message}, nil
				}
				return server.CreateRVToolsAssessmentV2500JSONResponse{Message: failure.message}, nil
			}
		default:
			_ = part.Close()
		}
	}

	if err := validator.ValidateName(name); err != nil {
		logger.Error(err).WithString("step", "validation").Log()
		return server.CreateRVToolsAssessmentV2400JSONResponse{Message: err.Error()}, nil
	}

	if err := validateXLSXFile(filepath); err != nil {
		logger.Error(err).WithString("step", "validation").Log()
		var invalid *validator.ErrInvalidFile
		if errors.As(err, &invalid) {
			return server.CreateRVToolsAssessmentV2400JSONResponse{Message: err.Error()}, nil
		}
		return server.CreateRVToolsAssessmentV2500JSONResponse{Message: err.Error()}, nil
	}

	logger.Step("file_received").WithInt("file_size", int(fileSize)).Log()

	form := svcmappers.TransactionCreateForm{
		AssessmentID:   uuid.New(),
		AssessmentName: name,
		OrgID:          user.Organization,
		Username:       user.Username,
		FirstName:      user.FirstName,
		LastName:       user.LastName,
		Operation:      "create",
	}

	res, err := h.transactionSrv.Create(ctx, form)
	if err != nil {
		switch err.(type) {
		case *service.ErrDuplicateKey:
			return server.CreateRVToolsAssessmentV2400JSONResponse{Message: err.Error()}, nil
		default:
			return server.CreateRVToolsAssessmentV2500JSONResponse{Message: fmt.Sprintf("failed to create transaction: %v", err)}, nil
		}
	}

	defer func() {
		if canCleanup {
			_ = h.transactionSrv.Rollback(context.WithoutCancel(ctx), res.Transaction.ID)
		}
	}()

	jobArgs := model.RVToolsJobArgs{
		OperationType: model.CreateOperationType,
		File:          filepath,
		Filename:      filename,
		OrgID:         user.Organization,
		Username:      user.Username,
		TransactionID: res.Transaction.ID,
		FirstName:     user.FirstName,
		LastName:      user.LastName,
	}

	job, err := h.jobSrv.CreateRVToolsJob(ctx, jobArgs)
	if err != nil {
		logger.Error(err).Log()
		return server.CreateRVToolsAssessmentV2500JSONResponse{Message: "failed to create job"}, nil
	}
	canCleanup = false

	logger.Success().WithParam("job_id", job.Id).Log()

	jobs, err := h.jobSrv.ListJobs(ctx, service.NewJobFilter().WithTransactionID(res.Transaction.ID))
	if err != nil {
		return server.CreateRVToolsAssessmentV2500JSONResponse{Message: fmt.Sprintf("failed to list transaction jobs: %v", err)}, nil
	}

	return server.CreateRVToolsAssessmentV2201JSONResponse(mappers.AssessmentTransactionToAPI(res.Transaction, jobs)), nil
}

// UploadRvtoolsToAssessment (PUT /api/v2/assessments/{id}/rvtools)
func (h *ServiceHandler) UploadRvtoolsToAssessment(ctx context.Context, request server.UploadRvtoolsToAssessmentRequestObject) (server.UploadRvtoolsToAssessmentResponseObject, error) {
	return server.UploadRvtoolsToAssessment400JSONResponse{Message: "to be removed"}, nil
}

// ListAssessmentsV2 (GET /api/v2/assessments)
func (h *ServiceHandler) ListAssessmentsV2(ctx context.Context, request server.ListAssessmentsV2RequestObject) (server.ListAssessmentsV2ResponseObject, error) {
	logger := log.NewDebugLogger("assessment_v2_handler").
		WithContext(ctx).
		Operation("list_assessments").
		Build()

	filter := service.NewAssessmentFilter()
	if request.Params.SourceType != nil {
		filter.WithSource(mappers.SourceTypeFromApi(*request.Params.SourceType))
	}

	assessments, err := h.assessmentSrv.ListAssessments(ctx, filter)
	if err != nil {
		logger.Error(err).Log()
		return server.ListAssessmentsV2500JSONResponse{Message: fmt.Sprintf("failed to list assessments: %v", err)}, nil
	}

	response := make([]api.AssessmentV2Summary, len(assessments))
	for i, assessment := range assessments {
		response[i] = mappers.AssessmentSummaryToApi(assessment)
	}
	return server.ListAssessmentsV2200JSONResponse(response), nil
}

// UpdateAssessmentV2 (PATCH /api/v2/assessments/{id})
func (h *ServiceHandler) UpdateAssessmentV2(ctx context.Context, request server.UpdateAssessmentV2RequestObject) (server.UpdateAssessmentV2ResponseObject, error) {
	logger := log.NewDebugLogger("assessment_v2_handler").
		WithContext(ctx).
		Operation("update_assessment").
		WithUUID("assessment_id", request.Id).
		WithRequestBody("request_body", request.Body).
		Build()

	if request.Body == nil || request.Body.Name == nil {
		logger.Error(fmt.Errorf("empty request body")).Log()
		return server.UpdateAssessmentV2400JSONResponse{Message: "empty body"}, nil
	}

	if err := validator.ValidateName(*request.Body.Name); err != nil {
		logger.Error(err).Log()
		return server.UpdateAssessmentV2400JSONResponse{Message: err.Error()}, nil
	}

	updatedAssessment, err := h.assessmentSrv.UpdateAssessment(ctx, request.Id, request.Body.Name)
	if err != nil {
		logger.Error(err).Log()
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.UpdateAssessmentV2404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.UpdateAssessmentV2403JSONResponse{Message: err.Error()}, nil
		case *service.ErrAgentUpdateForbidden, *service.ErrDuplicateKey:
			return server.UpdateAssessmentV2400JSONResponse{Message: err.Error()}, nil
		default:
			return server.UpdateAssessmentV2500JSONResponse{Message: fmt.Sprintf("failed to update assessment: %v", err)}, nil
		}
	}

	response, err := mappers.AssessmentToV2API(updatedAssessment)
	if err != nil {
		logger.Error(err).Log()
		return server.UpdateAssessmentV2500JSONResponse{Message: err.Error()}, nil
	}

	logger.Success().
		WithString("updated_name", updatedAssessment.Name).
		WithString("source_type", updatedAssessment.SourceType).
		Log()

	return server.UpdateAssessmentV2200JSONResponse(response), nil
}

// GetAssessmentV2 (GET /api/v2/assessments/{id})
func (h *ServiceHandler) GetAssessmentV2(ctx context.Context, request server.GetAssessmentV2RequestObject) (server.GetAssessmentV2ResponseObject, error) {
	logger := log.NewDebugLogger("assessment_v2_handler").
		WithContext(ctx).
		Operation("get_assessment").
		WithUUID("assessment_id", request.Id).
		Build()

	assessment, err := h.assessmentSrv.GetAssessment(ctx, request.Id)
	if err != nil {
		logger.Error(err).Log()
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.GetAssessmentV2404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.GetAssessmentV2403JSONResponse{Message: err.Error()}, nil
		default:
			return server.GetAssessmentV2500JSONResponse{Message: fmt.Sprintf("failed to get assessment: %v", err)}, nil
		}
	}

	response, err := mappers.AssessmentToV2API(assessment)
	if err != nil {
		logger.Error(err).Log()
		return server.GetAssessmentV2500JSONResponse{Message: err.Error()}, nil
	}

	return server.GetAssessmentV2200JSONResponse(response), nil
}

// GetVcenter (GET /api/v2/assessments/{id}/vcenters/{vid})
func (h *ServiceHandler) GetVcenter(ctx context.Context, request server.GetVcenterRequestObject) (server.GetVcenterResponseObject, error) {
	logger := log.NewDebugLogger("assessment_v2_handler").
		WithContext(ctx).
		Operation("get_vcenter").
		WithUUID("assessment_id", request.Id).
		WithUUID("vcenter_id", request.Vid).
		Build()

	inv, err := h.assessmentSrv.GetVcenterInventory(ctx, request.Id, request.Vid)
	if err != nil {
		logger.Error(err).Log()
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.GetVcenter404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.GetVcenter403JSONResponse{Message: err.Error()}, nil
		default:
			return server.GetVcenter500JSONResponse{Message: fmt.Sprintf("failed to get assessment: %v", err)}, nil
		}
	}

	return server.GetVcenter200JSONResponse{
		Data:     mappers.InventoryToV2API(*inv),
		Clusters: mappers.AssessmentClustersToAPI(inv.Inventory.Clusters),
	}, nil
}

// GetVcenterCluster (GET /api/v2/assessments/{id}/vcenters/{vid}/clusters/{cid})
func (h *ServiceHandler) GetVcenterCluster(ctx context.Context, request server.GetVcenterClusterRequestObject) (server.GetVcenterClusterResponseObject, error) {
	logger := log.NewDebugLogger("assessment_v2_handler").
		WithContext(ctx).
		Operation("get_vcenter_cluster").
		WithUUID("assessment_id", request.Id).
		WithUUID("vcenter_id", request.Vid).
		WithString("cluster_id", request.Cid).
		Build()

	clusterInv, err := h.assessmentSrv.GetClusterInventory(ctx, request.Id, request.Vid, request.Cid)
	if err != nil {
		logger.Error(err).Log()
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.GetVcenterCluster404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.GetVcenterCluster403JSONResponse{Message: err.Error()}, nil
		default:
			return server.GetVcenterCluster500JSONResponse{Message: fmt.Sprintf("failed to get assessment: %v", err)}, nil
		}
	}

	return server.GetVcenterCluster200JSONResponse(mappers.ClusterInventoryToAPI(*clusterInv)), nil
}

func (h *ServiceHandler) DeleteVCenter(ctx context.Context, request server.DeleteVCenterRequestObject) (server.DeleteVCenterResponseObject, error) {
	logger := log.NewDebugLogger("assessment_v2_handler").
		WithContext(ctx).
		Operation("delete_vcenter_inventory").
		WithUUID("assessment_id", request.Id).
		WithUUID("vcenter_id", request.Vid).
		Build()

	if err := h.assessmentSrv.DeleteVCenterInventory(ctx, request.Id, request.Vid); err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.DeleteVCenter404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.DeleteVCenter403JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).Log()
			return server.DeleteVCenter500JSONResponse{Message: "failed to delete vcenter inventory"}, nil
		}
	}

	logger.Success().Log()
	return server.DeleteVCenter204Response{}, nil
}

// StartAssessmentTransaction (PUT /api/v2/assessments/{id})
func (h *ServiceHandler) StartAssessmentTransaction(ctx context.Context, request server.StartAssessmentTransactionRequestObject) (server.StartAssessmentTransactionResponseObject, error) {
	logger := log.NewDebugLogger("job_handler").
		WithContext(ctx).
		Operation("update_rvtools_assessment").
		Build()

	user := auth.MustHaveUser(ctx)
	logger.Step("extract_user").WithString("org_id", user.Organization).WithString("username", user.Username).Log()

	assessment, err := h.assessmentSrv.GetAssessment(ctx, request.Id)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.StartAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.StartAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		default:
			return server.StartAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to get assessment: %v", err)}, nil
		}
	}

	if assessment.SourceType != service.SourceTypeRvtools {
		return server.StartAssessmentTransaction400JSONResponse{Message: "transaction only available for rvtools assessments"}, nil
	}

	filePath, filename, failure := readRVToolsFile(request.Body, logger)
	if failure != nil {
		if failure.badRequest {
			return server.StartAssessmentTransaction400JSONResponse{Message: failure.message}, nil
		}
		return server.StartAssessmentTransaction500JSONResponse{Message: failure.message}, nil
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(filePath)
		}
	}()

	// todo: viewer may not be enough to create a transaction for assessments.

	form := svcmappers.TransactionCreateForm{
		AssessmentID:   assessment.ID,
		AssessmentName: assessment.Name,
		OrgID:          assessment.OrgID,
		Username:       assessment.Username,
		FirstName:      util.DerefString(assessment.OwnerFirstName),
		LastName:       util.DerefString(assessment.OwnerLastName),
		Operation:      "update",
	}

	res, err := h.transactionSrv.Create(ctx, form)
	if err != nil {
		switch err.(type) {
		case *service.ErrDuplicateKey:
			return server.StartAssessmentTransaction400JSONResponse{Message: err.Error()}, nil
		default:
			return server.StartAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to create transaction: %v", err)}, nil
		}
	}

	defer func() {
		if cleanup {
			_ = h.transactionSrv.Rollback(context.WithoutCancel(ctx), res.Transaction.ID)
		}
	}()

	jobArgs := model.RVToolsJobArgs{
		AssessmentID:  request.Id,
		TransactionID: res.Transaction.ID,
		OperationType: model.UpdateOperationType,
		File:          filePath,
		Filename:      filename,
		OrgID:         user.Organization,
		Username:      user.Username,
		FirstName:     user.FirstName,
		LastName:      user.LastName,
	}

	job, err := h.jobSrv.CreateRVToolsJob(ctx, jobArgs)
	if err != nil {
		logger.Error(err).Log()
		return server.StartAssessmentTransaction500JSONResponse{Message: "failed to create job"}, nil
	}
	cleanup = false

	logger.Success().WithParam("job_id", job.Id).Log()

	jobs, err := h.jobSrv.ListJobs(ctx, service.NewJobFilter().WithTransactionID(res.Transaction.ID))
	if err != nil {
		return server.StartAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to list transaction jobs: %v", err)}, nil
	}

	if res.IsTransactionExist {
		return server.StartAssessmentTransaction200JSONResponse(mappers.AssessmentTransactionToAPI(res.Transaction, jobs)), nil
	}

	return server.StartAssessmentTransaction201JSONResponse(mappers.AssessmentTransactionToAPI(res.Transaction, jobs)), nil
}

// UploadAssessmentTransactionFile (PUT /api/v2/assessments/{id}/transactions/{tx_id})
func (h *ServiceHandler) UploadAssessmentTransactionFile(ctx context.Context, request server.UploadAssessmentTransactionFileRequestObject) (server.UploadAssessmentTransactionFileResponseObject, error) {
	logger := log.NewDebugLogger("job_handler").
		WithContext(ctx).
		Operation("update_rvtools_assessment").
		Build()

	user := auth.MustHaveUser(ctx)

	transaction, err := h.transactionSrv.Get(ctx, request.TxId)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.UploadAssessmentTransactionFile404JSONResponse{Message: err.Error()}, nil
		default:
			return server.UploadAssessmentTransactionFile500JSONResponse{Message: fmt.Sprintf("failed to get transaction: %v", err)}, nil
		}
	}

	if user.Username != transaction.Username {
		return server.UploadAssessmentTransactionFile403JSONResponse{Message: "forbidden"}, nil
	}

	filePath, filename, failure := readRVToolsFile(request.Body, logger)
	if failure != nil {
		if failure.badRequest {
			return server.UploadAssessmentTransactionFile400JSONResponse{Message: failure.message}, nil
		}
		return server.UploadAssessmentTransactionFile500JSONResponse{Message: failure.message}, nil
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(filePath)
		}
	}()

	jobArgs := model.RVToolsJobArgs{
		AssessmentID:  request.Id,
		TransactionID: transaction.ID,
		OperationType: model.UpdateOperationType,
		File:          filePath,
		Filename:      filename,
		OrgID:         transaction.OrgID,
		Username:      transaction.Username,
		FirstName:     transaction.FirstName,
		LastName:      transaction.LastName,
	}

	_, err = h.jobSrv.CreateRVToolsJob(ctx, jobArgs)
	if err != nil {
		logger.Error(err).Log()
		return server.UploadAssessmentTransactionFile500JSONResponse{Message: "failed to create job"}, nil
	}

	cleanup = false

	return server.UploadAssessmentTransactionFile204Response{}, nil
}

// CommitAssessmentTransaction (POST /api/v2/assessments/{id}/transactions/{tx_id})
func (h *ServiceHandler) CommitAssessmentTransaction(ctx context.Context, request server.CommitAssessmentTransactionRequestObject) (server.CommitAssessmentTransactionResponseObject, error) {
	user := auth.MustHaveUser(ctx)

	transaction, err := h.transactionSrv.Get(ctx, request.TxId)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.CommitAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		default:
			return server.CommitAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to get transaction: %v", err)}, nil
		}
	}

	if user.Username != transaction.Username {
		return server.CommitAssessmentTransaction403JSONResponse{Message: "forbidden"}, nil
	}

	if err := h.transactionSrv.Commit(ctx, request.TxId); err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.CommitAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.CommitAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		default:
			return server.CommitAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to commit transaction: %v", err)}, nil
		}
	}

	assessment, err := h.assessmentSrv.GetAssessment(ctx, request.Id)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.CommitAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.CommitAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		default:
			return server.CommitAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to get assessment: %v", err)}, nil
		}
	}

	response, err := mappers.AssessmentToV2API(assessment)
	if err != nil {
		return server.CommitAssessmentTransaction500JSONResponse{Message: err.Error()}, nil
	}

	return server.CommitAssessmentTransaction200JSONResponse(response), nil
}

// RollbackAssessmentTransaction (DELETE /api/v2/assessments/{id}/transactions/{tx_id})
func (h *ServiceHandler) RollbackAssessmentTransaction(ctx context.Context, request server.RollbackAssessmentTransactionRequestObject) (server.RollbackAssessmentTransactionResponseObject, error) {
	user := auth.MustHaveUser(ctx)

	transaction, err := h.transactionSrv.Get(ctx, request.TxId)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.RollbackAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		default:
			return server.RollbackAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to get transaction: %v", err)}, nil
		}
	}

	if user.Username != transaction.Username {
		return server.RollbackAssessmentTransaction403JSONResponse{Message: "forbidden"}, nil
	}

	if err := h.transactionSrv.Rollback(ctx, request.TxId); err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.RollbackAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.RollbackAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		default:
			return server.RollbackAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to rollback transaction: %v", err)}, nil
		}
	}

	return server.RollbackAssessmentTransaction204Response{}, nil
}

func (h *ServiceHandler) GetAssessmentTransaction(ctx context.Context, request server.GetAssessmentTransactionRequestObject) (server.GetAssessmentTransactionResponseObject, error) {
	user := auth.MustHaveUser(ctx)

	transaction, err := h.transactionSrv.Get(ctx, request.TxId)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.GetAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		default:
			return server.GetAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to get transaction: %v", err)}, nil
		}
	}

	if user.Username != transaction.Username {
		return server.GetAssessmentTransaction403JSONResponse{Message: "forbidden"}, nil
	}

	jobs, err := h.jobSrv.ListJobs(ctx, service.NewJobFilter().WithTransactionID(transaction.ID))
	if err != nil {
		return server.GetAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to list transaction jobs: %v", err)}, nil
	}

	return server.GetAssessmentTransaction200JSONResponse(mappers.AssessmentTransactionToAPI(transaction, jobs)), nil
}

// readRVToolsFile expects a file part first. The caller owns the temporary file on success.
func readRVToolsFile(body *multipart.Reader, logger *log.OperationTracer) (string, string, *rvtoolsUploadFailure) {
	if body == nil {
		logger.Error(errors.New("empty request body")).Log()
		return "", "", &rvtoolsUploadFailure{message: "empty body", badRequest: true}
	}

	part, err := body.NextPart()
	if err != nil {
		logger.Error(err).WithString("step", "parse_multipart").Log()
		return "", "", &rvtoolsUploadFailure{message: "failed to parse form", badRequest: true}
	}
	if part.FormName() != "file" {
		return "", "", &rvtoolsUploadFailure{message: "file is required", badRequest: true}
	}

	path, filename, size, failure := saveRVToolsFilePart(part, logger)
	if failure != nil {
		return "", "", failure
	}

	if err := validateXLSXFile(path); err != nil {
		_ = os.Remove(path)
		logger.Error(err).WithString("step", "validation").Log()
		var invalid *validator.ErrInvalidFile
		if errors.As(err, &invalid) {
			return "", "", &rvtoolsUploadFailure{message: err.Error(), badRequest: true}
		}
		return "", "", &rvtoolsUploadFailure{message: err.Error()}
	}

	logger.Step("file_received").WithInt("file_size", int(size)).Log()
	return path, filename, nil
}

// saveRVToolsFilePart copies a single file part. The caller owns the path on success.
func saveRVToolsFilePart(part *multipart.Part, logger *log.OperationTracer) (string, string, int64, *rvtoolsUploadFailure) {
	file, err := os.CreateTemp("", "rvtools-upload-*.xlsx")
	if err != nil {
		logger.Error(err).WithString("step", "create_temp_file").Log()
		return "", "", 0, &rvtoolsUploadFailure{message: "failed to create temp file"}
	}
	path := file.Name()
	fileName := part.FileName()
	keepFile := false
	defer func() {
		if !keepFile {
			_ = os.Remove(path)
		}
	}()

	size, copyErr := io.Copy(file, io.LimitReader(part, maxUploadSize+1))
	closeErr := file.Close()
	if copyErr != nil {
		logger.Error(copyErr).WithString("step", "write_temp_file").Log()
		return "", "", 0, &rvtoolsUploadFailure{message: "failed to read file", badRequest: true}
	}
	if closeErr != nil {
		logger.Error(closeErr).WithString("step", "close_temp_file").Log()
		return "", "", 0, &rvtoolsUploadFailure{message: "failed to write temp file"}
	}
	if size == 0 {
		logger.Error(errors.New("rvtools file is empty")).WithString("step", "validation").Log()
		return "", "", 0, &rvtoolsUploadFailure{message: "rvtools file is empty", badRequest: true}
	}
	if size > maxUploadSize {
		logger.Error(errors.New("file exceeds maximum upload size")).WithString("step", "validation").Log()
		return "", "", 0, &rvtoolsUploadFailure{
			message:    fmt.Sprintf("file exceeds maximum upload size of %d MiB", maxUploadSize>>20),
			badRequest: true,
		}
	}
	if err := part.Close(); err != nil {
		logger.Error(err).WithString("step", "close_part").Log()
		return "", "", 0, &rvtoolsUploadFailure{message: "failed to close part"}
	}

	keepFile = true
	return path, fileName, size, nil
}
