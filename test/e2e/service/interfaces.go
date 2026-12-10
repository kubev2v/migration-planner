package service

import (
	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/api/v1alpha1"
)

// PlannerService defines the interface for interacting with the planner service
type PlannerService interface {
	sourceApi
	imageApi
	assessmentApi
	jobApi
	partnerApi
	accountsApi
	estimationApi
}

type sourceApi interface {
	CreateSource(string) (*v1alpha1.Source, error)
	GetSource(uuid.UUID) (*v1alpha1.Source, error)
	GetSources() (*v1alpha1.SourceList, error)
	RemoveSource(uuid.UUID) error
	RemoveSources() error
	UpdateSource(uuid.UUID, *v1alpha1.Inventory) error
}

type imageApi interface {
	GetImageUrl(uuid.UUID) (string, error)
}

type assessmentApi interface {
	CreateAssessment(name, sourceType string, sourceId *uuid.UUID, inventory *v1alpha1.Inventory) (*v1alpha1.AssessmentV2, error)
	CheckAssessmentName(name string) (int, error)
	CreateRVToolsTransaction(name, filename string) (*v1alpha1.AssessmentTransaction, error)
	StartAssessmentTransaction(id uuid.UUID, filename string) (*v1alpha1.AssessmentTransaction, error)
	GetAssessmentTransaction(id, txID uuid.UUID) (*v1alpha1.AssessmentTransaction, error)
	UploadAssessmentTransactionFile(id, txID uuid.UUID, filename string) error
	CommitAssessmentTransaction(id, txID uuid.UUID) (*v1alpha1.AssessmentV2, error)
	RollbackAssessmentTransaction(id, txID uuid.UUID) error
	GetVCenter(uuid.UUID, string) (*v1alpha1.AssessmentVCenterV2, error)
	GetVCenterCluster(uuid.UUID, string, string) (*v1alpha1.InventoryData, error)
	DeleteVCenterInventory(uuid.UUID, string) (int, error)
	GetAssessment(uuid.UUID) (*v1alpha1.AssessmentV2, error)
	GetAssessmentSummary(uuid.UUID) (*v1alpha1.AssessmentV2Summary, error)
	GetAssessments() ([]v1alpha1.AssessmentV2Summary, error)
	UpdateAssessment(uuid.UUID, string) (*v1alpha1.AssessmentV2, error)
	RemoveAssessment(uuid.UUID) error
	ShareAssessment(uuid.UUID) (int, error)
	UnshareAssessment(uuid.UUID) (int, error)
}

type jobApi interface {
	GetJob(id int64) (*v1alpha1.Job, error)
	CancelJob(id int64) (*v1alpha1.Job, error)
}

type partnerApi interface {
	ListPartners() (*v1alpha1.GroupList, error)
	CreatePartnerRequest(uuid.UUID, v1alpha1.PartnerRequestCreate) (*v1alpha1.PartnerRequest, int, error)
	ListPartnerRequests() (*v1alpha1.PartnerRequestList, error)
	CancelPartnerRequest(uuid.UUID) error
	UpdatePartnerRequest(uuid.UUID, v1alpha1.PartnerRequestUpdate) (*v1alpha1.PartnerRequest, int, error)
	GetPartner(uuid.UUID) (*v1alpha1.Group, error)
	LeavePartner(uuid.UUID) error
	ListCustomers() (*v1alpha1.CustomerList, error)
	RemoveCustomer(string) error
}

type estimationApi interface {
	CalculateMigrationComplexity(uuid.UUID, string) (int, error)
	CalculateMigrationEstimation(uuid.UUID, string) (int, error)
	CalculateMigrationEstimationByComplexity(uuid.UUID, string) (int, error)
}

type accountsApi interface {
	GetIdentity() (*v1alpha1.Identity, error)
	CreateGroup(v1alpha1.GroupCreate) (*v1alpha1.Group, error)
	DeleteGroup(uuid.UUID) error
	CreateGroupMember(uuid.UUID, v1alpha1.MemberCreate) (*v1alpha1.Member, error)
	DeleteGroupMember(uuid.UUID, string) error
}
