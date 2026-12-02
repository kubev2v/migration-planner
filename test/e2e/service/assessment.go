package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/api/v1alpha1"
	internalclient "github.com/kubev2v/migration-planner/internal/api/client"
	"go.uber.org/zap"
)

// CreateAssessment creates a new assessment per the OpenAPI spec
func (s *plannerService) CreateAssessment(name, sourceType string, sourceId *uuid.UUID, inventory *v1alpha1.Inventory) (*v1alpha1.AssessmentV2, error) {
	zap.S().Infof("[PlannerService] Create assessment [user: %s, organization: %s]", s.credentials.Username, s.credentials.Organization)

	body := v1alpha1.CreateAssessmentJSONRequestBody{
		Name:       name,
		SourceType: sourceType,
		Inventory:  inventory,
	}
	if sourceId != nil {
		sid := *sourceId
		body.SourceId = &sid
	}

	reqBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	res, err := s.api.PostRequest(apiV2AssessmentsPath, reqBody)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	parsed, err := internalclient.ParseCreateAssessmentResponse(res)
	if err != nil {
		return nil, fmt.Errorf("failed to create assessment. status: %d, err: %v", res.StatusCode, err)
	}

	if parsed.HTTPResponse.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("failed to create assessment. bad res status code: %d. res body: %v", res.StatusCode, string(parsed.Body))
	}

	return parsed.JSON201, nil
}

func (s *plannerService) CreateRVToolsTransaction(name, filename string) (*v1alpha1.AssessmentTransaction, error) {
	res, err := s.api.MultipartRequest(apiV2AssessmentsRVToolsPath, filename, name)
	if err != nil {
		return nil, err
	}
	parsed, err := internalclient.ParseCreateRVToolsAssessmentV2Response(res)
	if err != nil {
		return nil, fmt.Errorf("decode RVTools create response with status code %d: %w", res.StatusCode, err)
	}

	if parsed.StatusCode() != http.StatusAccepted {
		return nil, fmt.Errorf("create RVTools transaction: status code: %d, body: %s", res.StatusCode, parsed.Body)
	}
	tx := parsed.JSON202
	if tx == nil || tx.AssessmentId == uuid.Nil || tx.TxId == uuid.Nil || tx.JobId <= 0 {
		return nil, fmt.Errorf("create RVTools transaction: missing assessment, transaction, or job ID")
	}
	return s.GetAssessmentTransaction(tx.AssessmentId, tx.TxId)
}

// GetJob retrieves a job by ID
func (s *plannerService) GetJob(id int64) (*v1alpha1.Job, error) {
	res, err := s.api.GetRequest(fmt.Sprintf("%s/%d", apiV2AssessmentsJobsPath, id))
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	parsed, err := internalclient.ParseGetJobResponse(res)
	if err != nil {
		return nil, fmt.Errorf("failed to get job. status: %d, err: %v", res.StatusCode, err)
	}

	if parsed.HTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to get job. bad res status code: %d. res body: %v", res.StatusCode, string(parsed.Body))
	}

	return parsed.JSON200, nil
}

// CancelJob cancels a job by ID
func (s *plannerService) CancelJob(id int64) (*v1alpha1.Job, error) {
	zap.S().Infof("[PlannerService] Cancel job %d [user: %s, organization: %s]", id, s.credentials.Username, s.credentials.Organization)

	res, err := s.api.DeleteRequest(fmt.Sprintf("%s/%d", apiV2AssessmentsJobsPath, id))
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	parsed, err := internalclient.ParseCancelJobResponse(res)
	if err != nil || parsed.HTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to cancel job. status: %d, err: %v", res.StatusCode, err)
	}

	if parsed.HTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to cancel job. bad res status code: %d. res body: %v", res.StatusCode, string(parsed.Body))
	}
	return parsed.JSON200, nil
}

func (s *plannerService) GetAssessment(id uuid.UUID) (*v1alpha1.AssessmentV2, error) {
	zap.S().Infof("[PlannerService] Get assessment [user: %s, organization: %s]", s.credentials.Username, s.credentials.Organization)

	res, err := s.api.GetRequest(path.Join(apiV2AssessmentsPath, id.String()))
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	parsed, err := internalclient.ParseGetAssessmentV2Response(res)
	if err != nil {
		return nil, fmt.Errorf("failed to get assessment. status: %d, err: %v", res.StatusCode, err)
	}

	if parsed.HTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to get assessment. bad res status code: %d. res body: %v", res.StatusCode, string(parsed.Body))
	}

	return parsed.JSON200, nil
}

// GetAssessments lists all assessments
func (s *plannerService) GetAssessments() ([]v1alpha1.AssessmentV2Summary, error) {
	zap.S().Infof("[PlannerService] Get assessments [user: %s, organization: %s]", s.credentials.Username, s.credentials.Organization)

	res, err := s.api.GetRequest(apiV2AssessmentsPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	parsed, err := internalclient.ParseListAssessmentsV2Response(res)
	if err != nil {
		return nil, fmt.Errorf("failed to list assessments. status: %d", res.StatusCode)
	}

	if parsed.HTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to list assessments. bad res status code: %d. res body: %v", res.StatusCode, string(parsed.Body))
	}
	return *parsed.JSON200, nil
}

// UpdateAssessment updates an assessment's name
func (s *plannerService) UpdateAssessment(id uuid.UUID, name string) (*v1alpha1.AssessmentV2, error) {
	zap.S().Infof("[PlannerService] Update assessment [user: %s, organization: %s]", s.credentials.Username, s.credentials.Organization)

	body := v1alpha1.UpdateAssessmentV2JSONRequestBody{
		Name: &name,
	}
	reqBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	res, err := s.api.PatchRequest(path.Join(apiV2AssessmentsPath, id.String()), reqBody)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	parsed, err := internalclient.ParseUpdateAssessmentV2Response(res)
	if err != nil {
		return nil, fmt.Errorf("failed to update assessment. status: %d", res.StatusCode)
	}

	if parsed.HTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to update assessment. bad res status code: %d. res body: %v", res.StatusCode, string(parsed.Body))
	}
	return parsed.JSON200, nil
}

// ShareAssessment shares an assessment with the user's partner organization
func (s *plannerService) ShareAssessment(id uuid.UUID) (int, error) {
	zap.S().Infof("[PlannerService] Share assessment %s [user: %s, organization: %s]", id, s.credentials.Username, s.credentials.Organization)

	res, err := s.api.PostRequest(path.Join(apiV2AssessmentsPath, id.String(), "share"), nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, fmt.Errorf("failed to share assessment. status: %d, body: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return res.StatusCode, nil
}

// UnshareAssessment unshares an assessment from the user's partner organization
func (s *plannerService) UnshareAssessment(id uuid.UUID) (int, error) {
	zap.S().Infof("[PlannerService] Unshare assessment %s [user: %s, organization: %s]", id, s.credentials.Username, s.credentials.Organization)

	res, err := s.api.DeleteRequest(path.Join(apiV2AssessmentsPath, id.String(), "share"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, fmt.Errorf("failed to unshare assessment. status: %d, body: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return res.StatusCode, nil
}

// RemoveAssessment deletes a specific assessment by ID
func (s *plannerService) RemoveAssessment(id uuid.UUID) error {
	zap.S().Infof("[PlannerService] Delete assessment [user: %s, organization: %s]", s.credentials.Username, s.credentials.Organization)

	res, err := s.api.DeleteRequest(path.Join(apiV2AssessmentsPath, id.String()))
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(res.Body)
		return fmt.Errorf("failed to delete assessment. status: %d, body: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// GetAssessmentSummary retrieves assessment metadata from the v2 list endpoint.
func (s *plannerService) GetAssessmentSummary(id uuid.UUID) (*v1alpha1.AssessmentV2Summary, error) {
	assessments, err := s.GetAssessments()
	if err != nil {
		return nil, err
	}
	for _, assessment := range assessments {
		if assessment.Id == id {
			return &assessment, nil
		}
	}
	return nil, fmt.Errorf("assessment %s not found in v2 assessment list", id)
}

func (s *plannerService) CheckAssessmentName(name string) (int, error) {
	query := url.Values{"name": {name}}
	res, err := s.api.request(http.MethodHead, apiV2AssessmentsPath+"?"+query.Encode(), nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	return res.StatusCode, nil
}

func (s *plannerService) StartAssessmentTransaction(id uuid.UUID, filename string) (*v1alpha1.AssessmentTransaction, error) {
	res, err := s.api.MultipartPutRequest(path.Join(apiV2AssessmentsPath, id.String()), filename)
	if err != nil {
		return nil, err
	}
	parsed, err := internalclient.ParseStartAssessmentTransactionResponse(res)
	if err != nil {
		return nil, fmt.Errorf("decode RVTools update response with status code %d: %w", res.StatusCode, err)
	}
	if parsed.StatusCode() != http.StatusAccepted {
		return nil, fmt.Errorf("start assessment transaction: status code: %d, body: %s", res.StatusCode, parsed.Body)
	}
	tx := parsed.JSON202
	if tx == nil || tx.AssessmentId != id || tx.TxId == uuid.Nil || tx.JobId <= 0 {
		return nil, fmt.Errorf("start assessment transaction: invalid assessment, transaction, or job ID")
	}
	return s.GetAssessmentTransaction(tx.AssessmentId, tx.TxId)
}

func (s *plannerService) GetAssessmentTransaction(id, txID uuid.UUID) (*v1alpha1.AssessmentTransaction, error) {
	res, err := s.api.GetRequest(path.Join(apiV2AssessmentsPath, id.String(), "transactions", txID.String()))
	if err != nil {
		return nil, err
	}
	parsed, err := internalclient.ParseGetAssessmentTransactionResponse(res)
	if err != nil {
		return nil, fmt.Errorf("decode assessment transaction response with status code %d: %w", res.StatusCode, err)
	}
	if parsed.StatusCode() != http.StatusOK {
		return nil, fmt.Errorf("get assessment transaction: status code: %d, body: %s", res.StatusCode, parsed.Body)
	}
	if parsed.JSON200 == nil {
		return nil, fmt.Errorf("get assessment transaction: missing transaction response")
	}
	return parsed.JSON200, nil
}

func (s *plannerService) UploadAssessmentTransactionFile(id, txID uuid.UUID, filename string) error {
	res, err := s.api.MultipartPutRequest(path.Join(apiV2AssessmentsPath, id.String(), "transactions", txID.String()), filename)
	if err != nil {
		return err
	}
	parsed, err := internalclient.ParseUploadAssessmentTransactionFileResponse(res)
	if err != nil {
		return fmt.Errorf("decode RVTools upload response with status code %d: %w", res.StatusCode, err)
	}
	if parsed.StatusCode() != http.StatusAccepted {
		return fmt.Errorf("upload assessment transaction file: status code: %d, body: %s", res.StatusCode, parsed.Body)
	}
	tx := parsed.JSON202
	if tx == nil || tx.AssessmentId != id || tx.TxId != txID || tx.JobId <= 0 {
		return fmt.Errorf("upload assessment transaction file: invalid assessment, transaction, or job ID")
	}
	return nil
}

func (s *plannerService) CommitAssessmentTransaction(id, txID uuid.UUID) (*v1alpha1.AssessmentV2, error) {
	res, err := s.api.PostRequest(path.Join(apiV2AssessmentsPath, id.String(), "transactions", txID.String()), nil)
	if err != nil {
		return nil, err
	}
	parsed, err := internalclient.ParseCommitAssessmentTransactionResponse(res)
	if err != nil {
		return nil, fmt.Errorf("decode assessment commit response with status code %d: %w", res.StatusCode, err)
	}
	if parsed.StatusCode() != http.StatusOK {
		return nil, fmt.Errorf("commit assessment transaction: status code: %d, body: %s", res.StatusCode, parsed.Body)
	}
	if parsed.JSON200 == nil {
		return nil, fmt.Errorf("commit assessment transaction: missing assessment response")
	}
	return parsed.JSON200, nil
}

func (s *plannerService) RollbackAssessmentTransaction(id, txID uuid.UUID) error {
	res, err := s.api.DeleteRequest(path.Join(apiV2AssessmentsPath, id.String(), "transactions", txID.String()))
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(res.Body)
		return fmt.Errorf("rollback assessment transaction: status code: %d, body: %s", res.StatusCode, body)
	}
	return nil
}

func (s *plannerService) GetVCenter(assessmentID uuid.UUID, vcenterID string) (*v1alpha1.AssessmentVCenterV2, error) {
	endpoint := path.Join(apiV2AssessmentsPath, assessmentID.String(), "vcenters", vcenterID)
	res, err := s.api.GetRequest(endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		return nil, fmt.Errorf("failed to get vCenter. status: %d, body: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}

	parsed, err := internalclient.ParseGetVcenterResponse(res)
	if err != nil {
		return nil, err
	}
	return parsed.JSON200, nil
}

func (s *plannerService) GetVCenterCluster(assessmentID uuid.UUID, vcenterID, clusterID string) (*v1alpha1.InventoryData, error) {
	endpoint := path.Join(apiV2AssessmentsPath, assessmentID.String(), "vcenters", vcenterID, "clusters", clusterID)
	res, err := s.api.GetRequest(endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		return nil, fmt.Errorf("failed to get vCenter. status: %d, body: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}

	parsed, err := internalclient.ParseGetVcenterClusterResponse(res)
	if err != nil {
		return nil, err
	}

	return parsed.JSON200, nil
}

func (s *plannerService) DeleteVCenterInventory(assessmentID uuid.UUID, vcenterID string) (int, error) {
	endpoint := path.Join(apiV2AssessmentsPath, assessmentID.String(), "vcenters", vcenterID)
	res, err := s.api.DeleteRequest(endpoint)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, fmt.Errorf("failed to delete vCenter inventory. status: %d, body: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	return res.StatusCode, nil
}
