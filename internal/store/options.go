package store

import (
	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"gorm.io/gorm"
)

type BaseQuerier struct {
	QueryFn []func(tx *gorm.DB) *gorm.DB
}

type JobQueryFilter BaseQuerier

func NewJobQueryFilter() *JobQueryFilter {
	return &JobQueryFilter{}
}

func (f *JobQueryFilter) WithTransactionID(transactionID uuid.UUID) *JobQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("args->>'transaction_id' = ?", transactionID.String())
	})
	return f
}

type RelationsQueryFilter BaseQuerier

func NewRelationsQueryFilter() *RelationsQueryFilter {
	return &RelationsQueryFilter{}
}

func (f *RelationsQueryFilter) ByResourceIDs(resourceType model.ResourceType, ids ...string) *RelationsQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("resource = ? AND resource_id IN ?", string(resourceType), ids)
	})
	return f
}

func (f *RelationsQueryFilter) BySubjectIDs(subjectType model.SubjectType, ids ...string) *RelationsQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("subject_namespace = ? AND subject_id IN ?", string(subjectType), ids)
	})
	return f
}

type AgentQueryFilter BaseQuerier

func NewAgentQueryFilter() *AgentQueryFilter {
	return &AgentQueryFilter{QueryFn: make([]func(tx *gorm.DB) *gorm.DB, 0)}
}

func (qf *AgentQueryFilter) BySourceID(sourceID string) *AgentQueryFilter {
	qf.QueryFn = append(qf.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("source_id = ?", sourceID)
	})
	return qf
}

type AgentQueryOptions BaseQuerier

func NewAgentQueryOptions() *AgentQueryOptions {
	return &AgentQueryOptions{QueryFn: make([]func(tx *gorm.DB) *gorm.DB, 0)}
}

func (qf *AgentQueryFilter) ByID(ids []string) *AgentQueryFilter {
	qf.QueryFn = append(qf.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("id IN ?", ids)
	})
	return qf
}

func (o *AgentQueryOptions) WithSortOrder(sort SortOrder) *AgentQueryOptions {
	o.QueryFn = append(o.QueryFn, func(tx *gorm.DB) *gorm.DB {
		switch sort {
		case SortByID:
			return tx.Order("id")
		case SortByUpdatedTime:
			return tx.Order("updated_at")
		case SortByCreatedTime:
			return tx.Order("created_at")
		default:
			return tx
		}
	})
	return o
}

type SourceQueryFilter BaseQuerier

func NewSourceQueryFilter() *SourceQueryFilter {
	return &SourceQueryFilter{QueryFn: make([]func(tx *gorm.DB) *gorm.DB, 0)}
}

func (sf *SourceQueryFilter) ByUsername(username string) *SourceQueryFilter {
	sf.QueryFn = append(sf.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("username = ?", username)
	})
	return sf
}

func (sf *SourceQueryFilter) ByOrgID(id string) *SourceQueryFilter {
	sf.QueryFn = append(sf.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("org_id = ?", id)
	})
	return sf
}

func (qf *SourceQueryFilter) ByOnPremises(isOnPremises bool) *SourceQueryFilter {
	qf.QueryFn = append(qf.QueryFn, func(tx *gorm.DB) *gorm.DB {
		if isOnPremises {
			return tx.Where("on_premises IS TRUE")
		}
		return tx.Where("on_premises IS NOT TRUE")
	})
	return qf
}

type SourceSubsetInventoryQueryFilter BaseQuerier

func NewSourceSubsetInventoryQueryFilter() *SourceSubsetInventoryQueryFilter {
	return &SourceSubsetInventoryQueryFilter{QueryFn: make([]func(tx *gorm.DB) *gorm.DB, 0)}
}

func (f *SourceSubsetInventoryQueryFilter) BySourceID(sourceID uuid.UUID) *SourceSubsetInventoryQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("source_id = ?", sourceID)
	})
	return f
}

type PartnerQueryFilter BaseQuerier

func NewPartnerQueryFilter() *PartnerQueryFilter {
	return &PartnerQueryFilter{QueryFn: make([]func(tx *gorm.DB) *gorm.DB, 0)}
}

func (f *PartnerQueryFilter) ByID(id uuid.UUID) *PartnerQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("id = ?", id)
	})
	return f
}

func (f *PartnerQueryFilter) ByUsername(username string) *PartnerQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("username = ?", username)
	})
	return f
}

func (f *PartnerQueryFilter) ByPartnerID(partnerID string) *PartnerQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("partner_id = ?", partnerID)
	})
	return f
}

func (f *PartnerQueryFilter) ByStatus(status model.RequestStatus) *PartnerQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("request_status = ?", status)
	})
	return f
}

func (f *PartnerQueryFilter) ByActiveStatus() *PartnerQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("request_status IN ?", []model.RequestStatus{model.RequestStatusPending, model.RequestStatusAccepted})
	})
	return f
}

type AssessmentQueryFilter struct {
	QueryFn []func(*gorm.DB) *gorm.DB
}

type AssessmentTransactionQueryFilter struct {
	QueryFn []func(*gorm.DB) *gorm.DB
}

func NewAssessmentTransactionQueryFilter() *AssessmentTransactionQueryFilter {
	return &AssessmentTransactionQueryFilter{}
}

func (f *AssessmentTransactionQueryFilter) WithAssessmentIDs(assessmentIDs ...uuid.UUID) *AssessmentTransactionQueryFilter {
	if len(assessmentIDs) == 0 {
		return f
	}

	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("assessment_id IN ?", assessmentIDs)
	})

	return f
}

func (f *AssessmentTransactionQueryFilter) WithOrgID(orgID string) *AssessmentTransactionQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("org_id = ?", orgID)
	})
	return f
}

func (f *AssessmentTransactionQueryFilter) WithUsername(username string) *AssessmentTransactionQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("username = ?", username)
	})
	return f
}

func (f *AssessmentTransactionQueryFilter) WithOperation(operation string) *AssessmentTransactionQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("operation = ?", operation)
	})
	return f
}

func (f *AssessmentTransactionQueryFilter) WithAssessmentNames(assessmentNames ...string) *AssessmentTransactionQueryFilter {
	if len(assessmentNames) == 0 {
		return f
	}

	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("assessment_name IN ?", assessmentNames)
	})

	return f
}

type AssessmentQueryOptions struct {
	QueryFn []func(*gorm.DB) *gorm.DB
}

func NewAssessmentQueryFilter() *AssessmentQueryFilter {
	return &AssessmentQueryFilter{}
}

func NewAssessmentQueryOptions() *AssessmentQueryOptions {
	return &AssessmentQueryOptions{}
}

func (f *AssessmentQueryFilter) WithIDs(ids []uuid.UUID) *AssessmentQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("id IN ?", ids)
	})
	return f
}

// Filter by username
func (f *AssessmentQueryFilter) WithUsername(username string) *AssessmentQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("username = ?", username)
	})
	return f
}

// Filter by organization ID
func (f *AssessmentQueryFilter) WithOrgID(orgID string) *AssessmentQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("org_id = ?", orgID)
	})
	return f
}

// Filter by source
func (f *AssessmentQueryFilter) WithSourceType(sourceType string) *AssessmentQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("source_type = ?", sourceType)
	})
	return f
}

// Filter by source ID
func (f *AssessmentQueryFilter) WithSourceID(sourceID string) *AssessmentQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("source_id = ?", sourceID)
	})
	return f
}

// Filter by exact name
func (f *AssessmentQueryFilter) WithName(name string) *AssessmentQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("name = ?", name)
	})
	return f
}

// Filter by name pattern
func (f *AssessmentQueryFilter) WithNameLike(pattern string) *AssessmentQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("name ILIKE ?", "%"+pattern+"%")
	})
	return f
}

// Limit results
func (o *AssessmentQueryOptions) WithLimit(limit int) *AssessmentQueryOptions {
	o.QueryFn = append(o.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Limit(limit)
	})
	return o
}

// Offset results
func (o *AssessmentQueryOptions) WithOffset(offset int) *AssessmentQueryOptions {
	o.QueryFn = append(o.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Offset(offset)
	})
	return o
}

// Order by specific field
func (o *AssessmentQueryOptions) WithOrder(order string) *AssessmentQueryOptions {
	o.QueryFn = append(o.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Order(order)
	})
	return o
}

// Group filters

type GroupQueryFilter BaseQuerier

func NewGroupQueryFilter() *GroupQueryFilter {
	return &GroupQueryFilter{QueryFn: make([]func(tx *gorm.DB) *gorm.DB, 0)}
}

func (f *GroupQueryFilter) ByKind(kind string) *GroupQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("kind = ?", kind)
	})
	return f
}

func (f *GroupQueryFilter) ByParentID(id uuid.UUID) *GroupQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("parent_id = ?", id)
	})
	return f
}

func (f *GroupQueryFilter) ByName(name string) *GroupQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("name ILIKE ?", "%"+name+"%")
	})
	return f
}

func (f *GroupQueryFilter) ByCompany(company string) *GroupQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("company ILIKE ?", "%"+company+"%")
	})
	return f
}

// Member filters

type MemberQueryFilter BaseQuerier

func NewMemberQueryFilter() *MemberQueryFilter {
	return &MemberQueryFilter{QueryFn: make([]func(tx *gorm.DB) *gorm.DB, 0)}
}

func (f *MemberQueryFilter) ByGroupID(id uuid.UUID) *MemberQueryFilter {
	f.QueryFn = append(f.QueryFn, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("group_id = ?", id)
	})
	return f
}
