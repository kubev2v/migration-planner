package service

import (
	"errors"
	"fmt"

	"github.com/google/uuid"
)

type ErrForbidden struct {
	error
}

func NewErrForbidden(resource string, id string) *ErrForbidden {
	return &ErrForbidden{fmt.Errorf("forbidden: insufficient permissions on %s %s", resource, id)}
}

type ErrInvalidVCenterID struct {
	error
}

func NewErrInvalidVCenterID(sourceID uuid.UUID, vCenterID string) *ErrInvalidVCenterID {
	return &ErrInvalidVCenterID{fmt.Errorf("source %s vcenter id is different than the one specified %s", sourceID, vCenterID)}
}

type ErrResourceNotFound struct {
	error
}

func NewErrResourceNotFound(id uuid.UUID, resourceType string) *ErrResourceNotFound {
	return &ErrResourceNotFound{fmt.Errorf("%s %s not found", resourceType, id)}
}

func NewErrResourceNotFoundByStr(id string, resourceType string) *ErrResourceNotFound {
	return &ErrResourceNotFound{fmt.Errorf("%s %s not found", resourceType, id)}
}

func NewErrSourceNotFound(id uuid.UUID) *ErrResourceNotFound {
	return NewErrResourceNotFound(id, "source")
}

func NewErrAgentNotFound(id uuid.UUID) *ErrResourceNotFound {
	return NewErrResourceNotFound(id, "agent")
}

func NewErrMemberNotFound(username string) *ErrResourceNotFound {
	return &ErrResourceNotFound{fmt.Errorf("member %s not found", username)}
}

type ErrFileCorrupted struct {
	error
}

func NewErrFileCorrupted(message string) *ErrFileCorrupted {
	return &ErrFileCorrupted{fmt.Errorf("bad request: %s", message)}
}

func NewErrRVToolsFileCorrupted(message string) *ErrFileCorrupted {
	return NewErrFileCorrupted(fmt.Sprintf("The provided RVTools file is corrupted: %s", message))
}

type ErrAgentUpdateForbidden struct {
	error
}

func NewErrAgentUpdateForbidden(sourceID, agentID uuid.UUID) *ErrAgentUpdateForbidden {
	return &ErrAgentUpdateForbidden{fmt.Errorf("agent %s is not associated with source %s", agentID, sourceID)}
}

type ErrSourceInventoryRequired struct {
	error
}

func NewErrSourceInventoryRequired(sourceID uuid.UUID) *ErrSourceInventoryRequired {
	return &ErrSourceInventoryRequired{fmt.Errorf("source %s must have main inventory before subsets can be created", sourceID)}
}

func NewErrAssessmentNotFound(id uuid.UUID) *ErrResourceNotFound {
	return NewErrResourceNotFound(id, "assessment")
}

func NewErrTransactionNotFound(id uuid.UUID) *ErrResourceNotFound {
	return NewErrResourceNotFound(id, "transaction")
}

func NewErrClusterNotFound(clusterID string, assessmentID uuid.UUID) *ErrResourceNotFound {
	return &ErrResourceNotFound{fmt.Errorf("cluster %s not found in assessment %s", clusterID, assessmentID)}
}

func NewErrClusterRequirementsNotFound(clusterID string, assessmentID uuid.UUID) *ErrResourceNotFound {
	return &ErrResourceNotFound{fmt.Errorf("no cluster requirements input found for cluster %s in assessment %s", clusterID, assessmentID)}
}

type ErrAssessmentCreationForbidden struct {
	error
}

func NewErrAssessmentCreationForbidden(sourceID uuid.UUID) *ErrAssessmentCreationForbidden {
	return &ErrAssessmentCreationForbidden{fmt.Errorf("forbidden to create assessment from source id:%s", sourceID)}
}

type ErrSourceHasNoInventory struct {
	error
}

func NewErrSourceHasNoInventory(sourceID uuid.UUID) *ErrSourceHasNoInventory {
	return &ErrSourceHasNoInventory{fmt.Errorf("source has no inventory: %s", sourceID)}
}

type ErrInventoryHasNoVMs struct {
	error
}

func NewErrInventoryHasNoVMs() *ErrInventoryHasNoVMs {
	return &ErrInventoryHasNoVMs{errors.New("no VMs found in inventory - cannot create assessment without VM data")}
}

type ErrMembershipMismatch struct {
	error
}

func NewErrMembershipMismatch(username string, groupID uuid.UUID) *ErrMembershipMismatch {
	return &ErrMembershipMismatch{fmt.Errorf("member %s does not belong to group %s", username, groupID)}
}

type ErrDuplicateKey struct {
	error
}

func NewErrDuplicateKey(resourceType, name string) *ErrDuplicateKey {
	return &ErrDuplicateKey{fmt.Errorf("%s with name %q already exists", resourceType, name)}
}

func NewErrMemberExistsInAnotherGroup(username string) *ErrDuplicateKey {
	return &ErrDuplicateKey{fmt.Errorf("member %q already belongs to another group", username)}
}

func NewErrAssessmentDuplicateName(name string) *ErrDuplicateKey {
	return NewErrDuplicateKey("assessment", name)
}

func NewErrTransactionDuplicateName(name string) *ErrDuplicateKey {
	return &ErrDuplicateKey{fmt.Errorf("transaction with assessment name: %s already exist", name)}
}

func NewErrSourceDuplicateName(name string) *ErrDuplicateKey {
	return NewErrDuplicateKey("source", name)
}

// Job-related errors

type ErrJobNotFound struct {
	JobID int64
}

func (e *ErrJobNotFound) Error() string {
	return fmt.Sprintf("job %d not found", e.JobID)
}

func NewErrJobNotFound(jobID int64) *ErrJobNotFound {
	return &ErrJobNotFound{JobID: jobID}
}

type ErrJobForbidden struct {
	JobID int64
}

func (e *ErrJobForbidden) Error() string {
	return fmt.Sprintf("access to job %d forbidden", e.JobID)
}

func NewErrJobForbidden(jobID int64) *ErrJobForbidden {
	return &ErrJobForbidden{JobID: jobID}
}

// Sizer-related errors

type ErrInvalidClusterInventory struct {
	error
}

func NewErrInvalidClusterInventory(clusterID string, reason string) *ErrInvalidClusterInventory {
	return &ErrInvalidClusterInventory{fmt.Errorf("cluster %s has invalid inventory: %s", clusterID, reason)}
}

type ErrInvalidRequest struct {
	error
}

func NewErrInvalidRequest(message string) *ErrInvalidRequest {
	return &ErrInvalidRequest{errors.New(message)}
}

type ErrInvalidSchema struct{ Msg string }

func (e *ErrInvalidSchema) Error() string { return e.Msg }

type ErrInvalidEstimationParam struct{ Msg string }

func (e *ErrInvalidEstimationParam) Error() string { return e.Msg }

type ErrNotACustomer struct {
	error
}

func NewErrNotACustomer(username string) *ErrNotACustomer {
	return &ErrNotACustomer{fmt.Errorf("user %s is not a customer with an accepted partner relationship", username)}
}

type ErrActiveRequestExists struct {
	error
}

func NewErrActiveRequestExists(username string) *ErrActiveRequestExists {
	return &ErrActiveRequestExists{fmt.Errorf("user %s already has an active partner request", username)}
}
