package v1alpha1

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"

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

// (POST /api/v2/assessments)
func (h *ServiceHandler) CreateAssessment(ctx context.Context, request server.CreateAssessmentRequestObject) (server.CreateAssessmentResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("create_assessment").
		WithRequestBody("request_body", request.Body).
		Build()

	user := auth.MustHaveUser(ctx)
	logger.Step("extract_user").WithString("org_id", user.Organization).WithString("username", user.Username).Log()

	if request.Body == nil {
		logger.Error(fmt.Errorf("empty request body")).Log()
		return server.CreateAssessment400JSONResponse{Message: "empty body"}, nil
	}

	form := *request.Body

	// Validate name first for better error message
	if err := validator.ValidateName(form.Name); err != nil {
		logger.Error(err).WithString("step", "validation").Log()
		return server.CreateAssessment400JSONResponse{Message: err.Error()}, nil
	}

	if err := validateAssessmentData(form); err != nil {
		logger.Error(err).WithString("step", "validation").Log()
		return server.CreateAssessment400JSONResponse{Message: err.Error()}, nil
	}

	createForm := mappers.AssessmentFormToCreateForm(form, user)
	logger.Step("mapped_form").WithString("source_type", createForm.SourceType).Log()

	logger.Step("create_assessment").
		WithUUID("id", createForm.ID).
		WithString("name", createForm.Name).
		WithString("org_id", createForm.OrgID).
		WithString("source", createForm.SourceType).
		WithUUIDPtr("source_id", createForm.SourceID).
		Log()

	// Build the assessment through the transaction flow (open -> stage -> commit),
	// the same path RVTools uses.
	txForm := svcmappers.TransactionCreateForm{
		AssessmentID:   createForm.ID,
		AssessmentName: createForm.Name,
		OrgID:          createForm.OrgID,
		Username:       createForm.Username,
		OwnerFirstName: util.DerefString(createForm.OwnerFirstName),
		OwnerLastName:  util.DerefString(createForm.OwnerLastName),
		Operation:      svcmodel.AssessmentCreate.String(),
		SourceType:     createForm.SourceType,
		SourceID:       createForm.SourceID,
	}
	if createForm.SourceType == service.SourceTypeInventory {
		txForm.Inventory = &createForm.MainInventory
	}

	transaction, err := h.assessmentSrv.BeginTransaction(ctx, txForm)
	if err != nil {
		logger.Error(err).WithString("step", "open_transaction").Log()
		switch err.(type) {
		case *service.ErrAssessmentCreationForbidden, *service.ErrForbidden:
			return server.CreateAssessment401JSONResponse{Message: err.Error()}, nil
		case *service.ErrSourceHasNoInventory, *service.ErrInventoryHasNoVMs,
			*service.ErrDuplicateKey, *service.ErrInvalidRequest:
			return server.CreateAssessment400JSONResponse{Message: err.Error()}, nil
		default:
			return server.CreateAssessment500JSONResponse{Message: err.Error()}, nil
		}
	}

	if err := h.assessmentSrv.CommitTransaction(ctx, transaction.AssessmentID, transaction.ID); err != nil {
		logger.Error(err).WithString("step", "commit_transaction").Log()
		switch err.(type) {
		case *service.ErrAssessmentCreationForbidden, *service.ErrForbidden:
			return server.CreateAssessment401JSONResponse{Message: err.Error()}, nil
		case *service.ErrSourceHasNoInventory, *service.ErrInventoryHasNoVMs,
			*service.ErrDuplicateKey, *service.ErrInvalidRequest:
			return server.CreateAssessment400JSONResponse{Message: err.Error()}, nil
		default:
			return server.CreateAssessment500JSONResponse{Message: err.Error()}, nil
		}
	}

	assessment, err := h.assessmentSrv.GetAssessment(ctx, transaction.AssessmentID)
	if err != nil {
		logger.Error(err).WithString("step", "get_assessment").Log()
		switch err.(type) {
		case *service.ErrAssessmentCreationForbidden, *service.ErrForbidden:
			return server.CreateAssessment401JSONResponse{Message: err.Error()}, nil
		case *service.ErrSourceHasNoInventory, *service.ErrInventoryHasNoVMs,
			*service.ErrDuplicateKey, *service.ErrInvalidRequest:
			return server.CreateAssessment400JSONResponse{Message: err.Error()}, nil
		default:
			return server.CreateAssessment500JSONResponse{Message: err.Error()}, nil
		}
	}

	logger.Success().
		WithUUID("assessment_id", assessment.ID).
		WithString("assessment_name", assessment.Name).
		WithString("source_type", assessment.SourceType).
		Log()

	return server.CreateAssessment201JSONResponse(mappers.AssessmentToV2API(assessment)), nil
}

// CheckAssessmentName (HEAD /api/v2/assessments)
func (h *ServiceHandler) CheckAssessmentName(ctx context.Context, request server.CheckAssessmentNameRequestObject) (server.CheckAssessmentNameResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("check_assessment_name").
		Build()

	if err := validator.ValidateName(request.Params.Name); err != nil {
		logger.Error(err).WithString("step", "validate_name").Log()
		return server.CheckAssessmentName400Response{}, nil
	}

	assessments, err := h.assessmentSrv.ListAssessments(ctx, service.NewAssessmentFilter().WithName(request.Params.Name))
	if err != nil {
		logger.Error(err).Log()
		return server.CheckAssessmentName500Response{}, nil
	}

	if len(assessments) > 0 {
		logger.Step("name_used_by_assessment").Log()
		return server.CheckAssessmentName409Response{}, nil
	}

	transactions, err := h.assessmentSrv.ListTransaction(ctx, service.NewAssessmentTransactionFilter().ByAssessmentName(request.Params.Name))
	if err != nil {
		logger.Error(err).Log()
		return server.CheckAssessmentName500Response{}, nil
	}

	if len(transactions) > 0 {
		logger.Step("name_used_by_transaction").Log()
		return server.CheckAssessmentName409Response{}, nil
	}

	logger.Success().Log()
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
		OwnerFirstName: user.FirstName,
		OwnerLastName:  user.LastName,
		Operation:      svcmodel.AssessmentCreate.String(),
		SourceType:     service.SourceTypeRvtools,
	}

	transaction, err := h.assessmentSrv.BeginTransaction(ctx, form)
	if err != nil {
		switch err.(type) {
		case *service.ErrDuplicateKey:
			return server.CreateRVToolsAssessmentV2409JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.CreateRVToolsAssessmentV2403JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).WithString("step", "open_transaction").Log()
			return server.CreateRVToolsAssessmentV2500JSONResponse{Message: fmt.Sprintf("failed to create transaction: %v", err)}, nil
		}
	}

	jobArgs := model.RVToolsJobArgs{
		AssessmentID:  transaction.AssessmentID,
		File:          filepath,
		Filename:      filename,
		OrgID:         user.Organization,
		Username:      user.Username,
		TransactionID: transaction.ID,
	}

	job, err := h.jobSrv.CreateRVToolsJob(ctx, jobArgs)
	if err != nil {
		logger.Error(err).WithString("step", "enqueue_job").WithUUID("transaction_id", transaction.ID).Log()
		return server.CreateRVToolsAssessmentV2500JSONResponse{Message: "failed to create job"}, nil
	}
	canCleanup = false

	jobs, err := h.jobSrv.ListJobs(ctx, service.NewJobFilter().WithTransactionID(transaction.ID))
	if err != nil {
		logger.Error(err).
			WithString("step", "list_jobs").
			WithUUID("transaction_id", transaction.ID).
			WithParam("job_id", job.Id).
			Log()
		return server.CreateRVToolsAssessmentV2500JSONResponse{Message: fmt.Sprintf("failed to list transaction jobs: %v", err)}, nil
	}

	logger.Success().WithUUID("transaction_id", transaction.ID).WithParam("job_id", job.Id).Log()
	return server.CreateRVToolsAssessmentV2202JSONResponse(mappers.AssessmentTransactionToAPI(transaction, jobs)), nil
}

// ListAssessmentsV2 (GET /api/v2/assessments)
func (h *ServiceHandler) ListAssessmentsV2(ctx context.Context, request server.ListAssessmentsV2RequestObject) (server.ListAssessmentsV2ResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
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
	logger := log.NewDebugLogger("assessment_handler").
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

	logger.Success().
		WithString("updated_name", updatedAssessment.Name).
		WithString("source_type", updatedAssessment.SourceType).
		Log()

	return server.UpdateAssessmentV2200JSONResponse(mappers.AssessmentToV2API(updatedAssessment)), nil
}

// GetAssessmentV2 (GET /api/v2/assessments/{id})
func (h *ServiceHandler) GetAssessmentV2(ctx context.Context, request server.GetAssessmentV2RequestObject) (server.GetAssessmentV2ResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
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

	return server.GetAssessmentV2200JSONResponse(mappers.AssessmentToV2API(assessment)), nil
}

// GetVcenter (GET /api/v2/assessments/{id}/vcenters/{vid})
func (h *ServiceHandler) GetVcenter(ctx context.Context, request server.GetVcenterRequestObject) (server.GetVcenterResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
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
	logger := log.NewDebugLogger("assessment_handler").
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

// DeleteVCenter (DELETE /api/v2/assessments/{id}/vcenters/{vid}
func (h *ServiceHandler) DeleteVCenter(ctx context.Context, request server.DeleteVCenterRequestObject) (server.DeleteVCenterResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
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

// (DELETE /api/v2/assessments/{id})
func (h *ServiceHandler) DeleteAssessment(ctx context.Context, request server.DeleteAssessmentRequestObject) (server.DeleteAssessmentResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("delete_assessment").
		WithUUID("assessment_id", request.Id).
		Build()

	assessmentID := request.Id

	if err := h.assessmentSrv.DeleteAssessment(ctx, assessmentID); err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			logger.Error(err).WithUUID("assessment_id", assessmentID).Log()
			return server.DeleteAssessment404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			logger.Error(err).WithUUID("assessment_id", assessmentID).Log()
			return server.DeleteAssessment403JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).WithUUID("assessment_id", assessmentID).Log()
			return server.DeleteAssessment500JSONResponse{Message: fmt.Sprintf("failed to delete assessment: %v", err)}, nil
		}
	}

	logger.Success().WithUUID("assessment_id", assessmentID).Log()
	return server.DeleteAssessment200JSONResponse{}, nil
}

// (POST /api/v2/assessments/{id}/share)
func (h *ServiceHandler) ShareAssessment(ctx context.Context, request server.ShareAssessmentRequestObject) (server.ShareAssessmentResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("share_assessment").
		WithUUID("assessment_id", request.Id).
		Build()

	if err := h.assessmentSrv.ShareAssessment(ctx, request.Id); err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.ShareAssessment404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.ShareAssessment403JSONResponse{Message: err.Error()}, nil
		case *service.ErrNotACustomer:
			return server.ShareAssessment400JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).Log()
			return server.ShareAssessment500JSONResponse{Message: fmt.Sprintf("failed to share assessment: %v", err)}, nil
		}
	}

	logger.Success().Log()
	return server.ShareAssessment200JSONResponse{Message: util.ToStrPtr("assessment shared with partner")}, nil
}

// (DELETE /api/v2/assessments/{id}/share)
func (h *ServiceHandler) UnshareAssessment(ctx context.Context, request server.UnshareAssessmentRequestObject) (server.UnshareAssessmentResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("unshare_assessment").
		WithUUID("assessment_id", request.Id).
		Build()

	if err := h.assessmentSrv.UnshareAssessment(ctx, request.Id); err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.UnshareAssessment404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.UnshareAssessment403JSONResponse{Message: err.Error()}, nil
		case *service.ErrNotACustomer:
			return server.UnshareAssessment400JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).Log()
			return server.UnshareAssessment500JSONResponse{Message: fmt.Sprintf("failed to unshare assessment: %v", err)}, nil
		}
	}

	logger.Success().Log()
	return server.UnshareAssessment200JSONResponse{Message: util.ToStrPtr("assessment unshared from partner")}, nil
}

// StartAssessmentTransaction (PUT /api/v2/assessments/{id})
func (h *ServiceHandler) StartAssessmentTransaction(ctx context.Context, request server.StartAssessmentTransactionRequestObject) (server.StartAssessmentTransactionResponseObject, error) {
	logger := log.NewDebugLogger("job_handler").
		WithContext(ctx).
		Operation("start_assessment_transaction").
		WithUUID("assessment_id", request.Id).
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
			logger.Error(err).WithString("step", "get_assessment").Log()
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

	form := svcmappers.TransactionCreateForm{
		AssessmentID:   assessment.ID,
		AssessmentName: assessment.Name,
		OrgID:          assessment.OrgID,
		Username:       assessment.Username,
		OwnerFirstName: util.DerefString(assessment.OwnerFirstName),
		OwnerLastName:  util.DerefString(assessment.OwnerLastName),
		Operation:      svcmodel.AssessmentUpdate.String(),
		SourceType:     service.SourceTypeRvtools,
	}

	transaction, err := h.assessmentSrv.BeginTransaction(ctx, form)
	if err != nil {
		switch err.(type) {
		case *service.ErrDuplicateKey:
			return server.StartAssessmentTransaction400JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.StartAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		case *service.ErrResourceNotFound:
			return server.StartAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).WithString("step", "open_transaction").Log()
			return server.StartAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to create transaction: %v", err)}, nil
		}
	}

	jobArgs := model.RVToolsJobArgs{
		AssessmentID:  request.Id,
		TransactionID: transaction.ID,
		File:          filePath,
		Filename:      filename,
		OrgID:         user.Organization,
		Username:      user.Username,
	}

	job, err := h.jobSrv.CreateRVToolsJob(ctx, jobArgs)
	if err != nil {
		logger.Error(err).WithString("step", "enqueue_job").WithUUID("transaction_id", transaction.ID).Log()
		return server.StartAssessmentTransaction500JSONResponse{Message: "failed to create job"}, nil
	}
	cleanup = false

	jobs, err := h.jobSrv.ListJobs(ctx, service.NewJobFilter().WithTransactionID(transaction.ID))
	if err != nil {
		logger.Error(err).
			WithString("step", "list_jobs").
			WithUUID("transaction_id", transaction.ID).
			WithParam("job_id", job.Id).
			Log()
		return server.StartAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to list transaction jobs: %v", err)}, nil
	}

	logger.Success().WithUUID("transaction_id", transaction.ID).WithParam("job_id", job.Id).Log()
	return server.StartAssessmentTransaction202JSONResponse(mappers.AssessmentTransactionToAPI(transaction, jobs)), nil
}

// UploadAssessmentTransactionFile (PUT /api/v2/assessments/{id}/transactions/{tx_id})
func (h *ServiceHandler) UploadAssessmentTransactionFile(ctx context.Context, request server.UploadAssessmentTransactionFileRequestObject) (server.UploadAssessmentTransactionFileResponseObject, error) {
	logger := log.NewDebugLogger("job_handler").
		WithContext(ctx).
		Operation("upload_assessment_transaction_file").
		WithUUID("assessment_id", request.Id).
		WithUUID("transaction_id", request.TxId).
		Build()

	transaction, err := h.assessmentSrv.GetTransaction(ctx, request.Id, request.TxId)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.UploadAssessmentTransactionFile404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.UploadAssessmentTransactionFile403JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).WithString("step", "get_transaction").WithUUID("transaction_id", request.TxId).Log()
			return server.UploadAssessmentTransactionFile500JSONResponse{Message: fmt.Sprintf("failed to get transaction: %v", err)}, nil
		}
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
		File:          filePath,
		Filename:      filename,
		OrgID:         transaction.OrgID,
		Username:      transaction.Username,
	}

	job, err := h.jobSrv.CreateRVToolsJob(ctx, jobArgs)
	if err != nil {
		logger.Error(err).WithString("step", "enqueue_job").WithUUID("transaction_id", transaction.ID).Log()
		return server.UploadAssessmentTransactionFile500JSONResponse{Message: "failed to create job"}, nil
	}

	cleanup = false

	logger.Success().WithUUID("transaction_id", transaction.ID).WithParam("job_id", job.Id).Log()
	return server.UploadAssessmentTransactionFile204Response{}, nil
}

// CommitAssessmentTransaction (POST /api/v2/assessments/{id}/transactions/{tx_id})
func (h *ServiceHandler) CommitAssessmentTransaction(ctx context.Context, request server.CommitAssessmentTransactionRequestObject) (server.CommitAssessmentTransactionResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("commit_assessment_transaction").
		WithUUID("assessment_id", request.Id).
		WithUUID("transaction_id", request.TxId).
		Build()

	if err := h.assessmentSrv.CommitTransaction(ctx, request.Id, request.TxId); err != nil {
		switch err.(type) {
		case *service.ErrInvalidRequest:
			return server.CommitAssessmentTransaction400JSONResponse{Message: err.Error()}, nil
		case *service.ErrResourceNotFound:
			return server.CommitAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.CommitAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		case *service.ErrDuplicateKey:
			return server.CommitAssessmentTransaction409JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).WithString("step", "commit_transaction").WithUUID("transaction_id", request.TxId).Log()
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
			logger.Error(err).WithString("step", "get_published_assessment").WithUUID("assessment_id", request.Id).Log()
			return server.CommitAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to get assessment: %v", err)}, nil
		}
	}

	logger.Success().WithUUID("transaction_id", request.TxId).Log()
	return server.CommitAssessmentTransaction200JSONResponse(mappers.AssessmentToV2API(assessment)), nil
}

// RollbackAssessmentTransaction (DELETE /api/v2/assessments/{id}/transactions/{tx_id})
func (h *ServiceHandler) RollbackAssessmentTransaction(ctx context.Context, request server.RollbackAssessmentTransactionRequestObject) (server.RollbackAssessmentTransactionResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("rollback_assessment_transaction").
		WithUUID("assessment_id", request.Id).
		WithUUID("transaction_id", request.TxId).
		Build()

	if err := h.assessmentSrv.RollbackTransaction(ctx, request.Id, request.TxId); err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.RollbackAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.RollbackAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).WithUUID("transaction_id", request.TxId).Log()
			return server.RollbackAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to rollback transaction: %v", err)}, nil
		}
	}

	logger.Success().WithUUID("transaction_id", request.TxId).Log()
	return server.RollbackAssessmentTransaction204Response{}, nil
}

func (h *ServiceHandler) GetAssessmentTransaction(ctx context.Context, request server.GetAssessmentTransactionRequestObject) (server.GetAssessmentTransactionResponseObject, error) {
	logger := log.NewDebugLogger("assessment_handler").
		WithContext(ctx).
		Operation("get_assessment_transaction").
		WithUUID("assessment_id", request.Id).
		WithUUID("transaction_id", request.TxId).
		Build()

	transaction, err := h.assessmentSrv.GetTransaction(ctx, request.Id, request.TxId)
	if err != nil {
		switch err.(type) {
		case *service.ErrResourceNotFound:
			return server.GetAssessmentTransaction404JSONResponse{Message: err.Error()}, nil
		case *service.ErrForbidden:
			return server.GetAssessmentTransaction403JSONResponse{Message: err.Error()}, nil
		default:
			logger.Error(err).WithString("step", "get_transaction").WithUUID("transaction_id", request.TxId).Log()
			return server.GetAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to get transaction: %v", err)}, nil
		}
	}

	jobs, err := h.jobSrv.ListJobs(ctx, service.NewJobFilter().WithTransactionID(transaction.ID))
	if err != nil {
		logger.Error(err).WithString("step", "list_jobs").WithUUID("transaction_id", transaction.ID).Log()
		return server.GetAssessmentTransaction500JSONResponse{Message: fmt.Sprintf("failed to list transaction jobs: %v", err)}, nil
	}

	logger.Success().WithUUID("transaction_id", transaction.ID).WithInt("job_count", len(jobs)).Log()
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

func validateAssessmentData(data interface{}) error {
	v := validator.NewValidator()
	v.Register(validator.NewAssessmentValidationRules()...)
	v.RegisterStructValidation(validator.AssessmentFormValidator(), api.AssessmentForm{})
	return v.Struct(data)
}
