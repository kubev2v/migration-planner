package service

import (
	"context"
	"errors"
	"fmt"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"

	"github.com/kubev2v/migration-planner/pkg/opa"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/service/helpers"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/log"
)

type AssessmentServicer interface {
	ListAssessments(ctx context.Context, filter *AssessmentFilter) ([]svcmodel.AssessmentSummary, error)
	GetAssessment(ctx context.Context, id uuid.UUID) (*svcmodel.Assessment, error)
	GetClusterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID, clusterId string) (*svcmodel.InventoryData, error)
	GetVcenterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID) (*svcmodel.AssessmentInventory, error)
	CreateAssessment(ctx context.Context, createForm mappers.AssessmentCreateForm) (*svcmodel.Assessment, error)
	UpdateAssessment(ctx context.Context, id uuid.UUID, name *string) (*svcmodel.Assessment, error)
	DeleteAssessment(ctx context.Context, id uuid.UUID) error
	DeleteVCenterInventory(ctx context.Context, assessmentID uuid.UUID, vcenterID uuid.UUID) error
	ShareAssessment(ctx context.Context, id uuid.UUID) error
	UnshareAssessment(ctx context.Context, id uuid.UUID) error
	AggregateInventories(ctx context.Context, assessmentID uuid.UUID, clusterIDs ...uuid.UUID) (svcmodel.AssessmentInventory, error)
	AssessmentTransactionServicer
}

const (
	SourceTypeAgent     string = "agent"
	SourceTypeInventory string = "inventory"
	SourceTypeRvtools   string = "rvtools"
)

type AssessmentService struct {
	*AssessmentTransactionService
	store        store.Store
	opaValidator *opa.Validator
	accountsSvc  *AccountsService
	logger       *log.StructuredLogger
}

func NewAssessmentService(store store.Store, opaValidator *opa.Validator, accountsSvc *AccountsService) AssessmentServicer {
	return &AssessmentService{
		AssessmentTransactionService: NewAssessmentTransactionService(store),
		store:                        store,
		opaValidator:                 opaValidator,
		accountsSvc:                  accountsSvc,
		logger:                       log.NewDebugLogger("assessment_service"),
	}
}

func (as *AssessmentService) ListAssessments(ctx context.Context, filter *AssessmentFilter) ([]svcmodel.AssessmentSummary, error) {
	user := auth.MustHaveUser(ctx)

	logger := as.logger.WithContext(ctx)
	tracer := logger.Operation("list_assessments").
		WithString("username", user.Username).
		WithString("org_id", user.Organization).
		WithString("source", filter.Source).
		WithString("source_id", filter.SourceID).
		WithString("name_like", filter.NameLike).
		WithInt("limit", filter.Limit).
		WithInt("offset", filter.Offset).
		Build()

	storeFilter := store.NewAssessmentQueryFilter()

	if len(filter.IDs) > 0 {
		storeFilter = storeFilter.WithIDs(filter.IDs)
	}
	if filter.Source != "" {
		storeFilter = storeFilter.WithSourceType(filter.Source)
	}
	if filter.SourceID != "" {
		storeFilter = storeFilter.WithSourceID(filter.SourceID)
	}
	if filter.NameLike != "" {
		storeFilter = storeFilter.WithNameLike(filter.NameLike)
	}
	if filter.Name != "" {
		storeFilter = storeFilter.WithName(filter.Name).WithOrgID(user.Organization).WithUsername(user.Username)
	}

	assessments, err := as.store.Assessment().List(ctx, storeFilter)
	if err != nil {
		return nil, fmt.Errorf("failed to list assessments: %w", err)
	}

	tracer.Success().WithInt("count", len(assessments)).Log()

	return assessments, nil
}

func (as *AssessmentService) GetAssessment(ctx context.Context, id uuid.UUID) (*svcmodel.Assessment, error) {
	logger := as.logger.WithContext(ctx)
	tracer := logger.Operation("get_assessment").
		WithUUID("assessment_id", id).
		Build()

	assessment, err := as.store.Assessment().Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return nil, NewErrAssessmentNotFound(id)
		}
		return nil, fmt.Errorf("failed to get assessment: %w", err)
	}

	tracer.Success().
		WithString("assessment_name", assessment.Name).
		WithString("source_type", assessment.SourceType).
		WithBool("has_source_id", assessment.SourceID != nil).
		Log()
	return assessment, nil
}

func (as *AssessmentService) GetClusterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID, clusterId string) (*svcmodel.InventoryData, error) {
	vi, err := as.GetVcenterInventory(ctx, assessmentId, vcenterID)
	if err != nil {
		return nil, err
	}
	cluster, ok := vi.Inventory.Clusters[clusterId]
	if !ok {
		return nil, NewErrClusterNotFound(clusterId, assessmentId)
	}
	return &cluster, nil
}

func (as *AssessmentService) GetVcenterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID) (*svcmodel.AssessmentInventory, error) {
	assessment, err := as.GetAssessment(ctx, assessmentId)
	if err != nil {
		return nil, err
	}

	var result svcmodel.AssessmentInventory

	switch assessment.SourceType {
	case SourceTypeRvtools:
		vcenterInv, err := assessment.GetSubsetInventory(vcenterID)
		if err != nil {
			return nil, NewErrResourceNotFound(vcenterID, "vcenter")
		}
		result = vcenterInv
	default:
		// For agent and manual uploads, subset inventories are treated as groups.
		// Currently, separate groups do not represent separate vCenters.
		// In addition, Must have exactly one main inventory for the whole vcenter
		result = assessment.MainInventory
	}

	if result.VCenterID != vcenterID.String() {
		return nil, NewErrResourceNotFound(vcenterID, "vcenter")
	}
	return &result, nil
}

func (as *AssessmentService) CreateAssessment(ctx context.Context, createForm mappers.AssessmentCreateForm) (*svcmodel.Assessment, error) {
	logger := as.logger.WithContext(ctx)
	tracer := logger.Operation("create_assessment").
		WithString("org_id", createForm.OrgID).
		WithString("name", createForm.Name).
		WithString("source_type", createForm.SourceType).
		WithUUIDPtr("source_id", createForm.SourceID).
		Build()

	assessment := createForm.ToModel()
	tracer.Step("convert_form_to_model").WithUUID("assessment_id", assessment.ID).Log()

	switch createForm.SourceType {
	case SourceTypeRvtools, SourceTypeInventory:
		inventoryCount := len(assessment.SubsetInventories) + 1
		tracer.Step("using_provided_inventories").WithInt("count", inventoryCount).Log()

	case "agent":
		tracer.Step("process_source").Log()
		source, err := as.store.Source().Get(ctx, *assessment.SourceID)
		if err != nil {
			return nil, err
		}
		if source.OrgID != assessment.OrgID || source.Username != assessment.Username {
			return nil, NewErrAssessmentCreationForbidden(source.ID)
		}
		if source.Inventory == nil {
			return nil, NewErrSourceHasNoInventory(source.ID)
		}

		mainInv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), assessment.ID, assessment.Name, false, source.Inventory)
		if err != nil {
			return nil, fmt.Errorf("failed to read source inventory: %w", err)
		}

		// TODO: move this validation to the source handler when inventory is pushed by the agent
		if mainInv.VMsCount == 0 {
			return nil, NewErrInventoryHasNoVMs()
		}

		assessment.MainInventory = mainInv
		assessment.SubsetInventories = nil

		sourceSubsetFilter := store.NewSourceSubsetInventoryQueryFilter().BySourceID(*assessment.SourceID)
		sourceSubsets, err := as.store.SourceSubsetInventory().List(ctx, sourceSubsetFilter)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch source subset inventories: %w", err)
		}
		tracer.Step("found_source_subsets").WithInt("count", len(sourceSubsets)).Log()

		for _, ss := range sourceSubsets {
			inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), assessment.ID, ss.Name, true, ss.Inventory)
			if err != nil {
				return nil, fmt.Errorf("failed to read subset inventory %q: %w", ss.Name, err)
			}
			assessment.SubsetInventories = append(assessment.SubsetInventories, inv)
		}

	default:
		return nil, fmt.Errorf("assessment must have either inventories or a source ID")
	}

	ctx, err := as.store.NewTransactionContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	createdAssessment, err := as.store.Assessment().Create(ctx, assessment)
	if err != nil {
		if errors.Is(err, store.ErrDuplicateKey) {
			return nil, NewErrAssessmentDuplicateName(assessment.Name)
		}
		return nil, fmt.Errorf("failed to create assessment: %w", err)
	}

	tracer.Step("assessment_created_in_db").
		WithUUID("created_assessment_id", createdAssessment.ID).
		WithInt("inventory_count", 1+len(assessment.SubsetInventories)).
		Log()

	if _, err := store.Commit(ctx); err != nil {
		return nil, err
	}

	tracer.Success().
		WithUUID("assessment_id", createdAssessment.ID).
		WithString("assessment_name", createdAssessment.Name).
		WithString("source_type", createdAssessment.SourceType).
		Log()

	return createdAssessment, nil
}

func (as *AssessmentService) UpdateAssessment(ctx context.Context, id uuid.UUID, name *string) (*svcmodel.Assessment, error) {
	logger := as.logger.WithContext(ctx)
	tracer := logger.Operation("update_assessment").
		WithUUID("assessment_id", id).
		WithStringPtr("new_name", name).
		Build()

	ctx, err := as.store.NewTransactionContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	assessment, err := as.store.Assessment().Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return nil, NewErrAssessmentNotFound(id)
		}
		return nil, fmt.Errorf("failed to get assessment: %w", err)
	}

	tracer.Step("assessment_exists").WithString("current_name", assessment.Name).WithBool("has_source_id", assessment.SourceID != nil).Log()

	if assessment.SourceID != nil {
		tracer.Step("updating_with_new_inventory").WithUUIDPtr("source_id", assessment.SourceID).Log()
		source, err := as.store.Source().Get(ctx, *assessment.SourceID)
		if err != nil {
			return nil, err
		}
		tracer.Step("source_retrieved").WithUUID("source_id", source.ID).Log()

		var inventories []svcmodel.AssessmentInventory
		if source.Inventory != nil {
			inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), assessment.ID, assessment.Name, true, source.Inventory)
			if err != nil {
				return nil, fmt.Errorf("failed to read source inventory: %w", err)
			}
			inventories = append(inventories, inv)
		}

		if _, err := as.store.Assessment().Update(ctx, id, name, inventories); err != nil {
			if errors.Is(err, store.ErrDuplicateKey) {
				return nil, NewErrAssessmentDuplicateName(assessment.Name)
			}
			return nil, fmt.Errorf("failed to update assessment: %w", err)
		}

		if _, err := store.Commit(ctx); err != nil {
			return nil, err
		}

		tracer.Success().WithString("update_type", "with_new_inventory").Log()
		return as.GetAssessment(ctx, id)
	}

	tracer.Step("updating_name_only").Log()
	if _, err = as.store.Assessment().Update(ctx, id, name, nil); err != nil {
		if errors.Is(err, store.ErrDuplicateKey) {
			return nil, NewErrAssessmentDuplicateName(assessment.Name)
		}
		return nil, fmt.Errorf("failed to update assessment: %w", err)
	}

	if _, err := store.Commit(ctx); err != nil {
		return nil, err
	}

	tracer.Success().WithString("update_type", "name_only").Log()
	return as.GetAssessment(ctx, id)
}

func (as *AssessmentService) DeleteAssessment(ctx context.Context, id uuid.UUID) error {
	logger := as.logger.WithContext(ctx)
	tracer := logger.Operation("delete_assessment").
		WithUUID("assessment_id", id).
		Build()

	assessment, err := as.store.Assessment().Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrAssessmentNotFound(id)
		}
		return fmt.Errorf("failed to get assessment: %w", err)
	}

	tracer.Step("assessment_exists_for_delete").
		WithString("assessment_name", assessment.Name).
		WithString("source_type", assessment.SourceType).
		WithBool("has_source_id", assessment.SourceID != nil).
		Log()

	if err := as.store.Assessment().Delete(ctx, id); err != nil {
		return fmt.Errorf("failed to delete assessment: %w", err)
	}
	tracer.Success().WithString("deleted_assessment_name", assessment.Name).Log()
	return nil
}

func (as *AssessmentService) DeleteVCenterInventory(ctx context.Context, assessmentID uuid.UUID, vcenterID uuid.UUID) error {
	logger := as.logger.WithContext(ctx)
	tracer := logger.Operation("delete_vcenter_inventory").
		WithUUID("assessment_id", assessmentID).
		WithUUID("vcenter_id", vcenterID).
		Build()

	ctx, err := as.store.NewTransactionContext(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	assessment, err := as.store.Assessment().Get(ctx, assessmentID)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrAssessmentNotFound(assessmentID)
		}
		return fmt.Errorf("failed to get assessment: %w", err)
	}

	// need to be sure vcenterID is not mainInventory ID
	inv, err := assessment.GetSubsetInventory(vcenterID)
	if err != nil {
		return NewErrResourceNotFound(vcenterID, "vcenter")
	}

	if err := as.store.Assessment().DeleteInventory(ctx, assessmentID, inv.ID); err != nil {
		return fmt.Errorf("failed to delete vcenter inventory: %w", err)
	}

	mainInventory, err := as.AggregateInventories(ctx, assessmentID)
	if err != nil {
		return err
	}

	if err := as.store.Assessment().UpsertInventories(ctx, mainInventory); err != nil {
		return fmt.Errorf("failed to save aggregated inventory: %w", err)
	}

	if _, err := as.store.Assessment().Update(ctx, assessmentID, nil, nil); err != nil {
		return fmt.Errorf("failed to update assessment: %w", err)
	}

	if _, err := store.Commit(ctx); err != nil {
		return err
	}

	tracer.Success().Log()

	return nil
}

func (as *AssessmentService) ShareAssessment(ctx context.Context, id uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	ctx, err := as.store.NewTransactionContext(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	// Verify assessment exists
	if _, err := as.store.Assessment().Get(ctx, id); err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrAssessmentNotFound(id)
		}
		return err
	}

	// Resolve identity — must be a customer with a partner
	identity, err := as.accountsSvc.GetIdentity(ctx, user)
	if err != nil {
		return err
	}
	if identity.Kind != KindCustomer || identity.PartnerID == nil {
		return NewErrNotACustomer(user.Username)
	}

	// Write viewer relation: assessment:id#viewer@org:partnerID
	updates := store.NewRelationshipBuilder().
		With(model.NewAssessmentResource(id.String()), model.ViewerRelation, model.NewOrgSubject(*identity.PartnerID)).
		Build()

	if err := as.store.Authz().WriteRelationships(ctx, updates); err != nil {
		return fmt.Errorf("failed to share assessment: %w", err)
	}

	if _, err := store.Commit(ctx); err != nil {
		return err
	}

	return nil
}

func (as *AssessmentService) UnshareAssessment(ctx context.Context, id uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	ctx, err := as.store.NewTransactionContext(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	// Verify assessment exists
	if _, err := as.store.Assessment().Get(ctx, id); err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrAssessmentNotFound(id)
		}
		return err
	}

	// Resolve identity — must be a customer with a partner
	identity, err := as.accountsSvc.GetIdentity(ctx, user)
	if err != nil {
		return err
	}
	if identity.Kind != KindCustomer || identity.PartnerID == nil {
		return NewErrNotACustomer(user.Username)
	}

	// Delete viewer relation: assessment:id#viewer@org:partnerID
	updates := store.NewRelationshipBuilder().
		Without(model.NewAssessmentResource(id.String()), model.ViewerRelation, model.NewOrgSubject(*identity.PartnerID)).
		Build()

	if err := as.store.Authz().WriteRelationships(ctx, updates); err != nil {
		return fmt.Errorf("failed to unshare assessment: %w", err)
	}

	if _, err := store.Commit(ctx); err != nil {
		return err
	}

	return nil
}

func (as *AssessmentService) CreateTransaction(ctx context.Context, form mappers.TransactionCreateForm) (svcmodel.AssessmentTransaction, error) {
	switch svcmodel.AssessmentOperation(form.Operation) {
	case svcmodel.AssessmentCreate:
		filter := store.NewAssessmentQueryFilter().WithName(form.AssessmentName).
			WithOrgID(form.OrgID).WithUsername(form.Username)
		existing, err := as.store.Assessment().List(ctx, filter)
		if err != nil {
			return svcmodel.AssessmentTransaction{}, fmt.Errorf("error listing old assessments: %w", err)
		}
		if len(existing) > 0 {
			return svcmodel.AssessmentTransaction{}, NewErrAssessmentDuplicateName(form.AssessmentName)
		}
	case svcmodel.AssessmentUpdate:
		if _, err := as.GetAssessment(ctx, form.AssessmentID); err != nil {
			return svcmodel.AssessmentTransaction{}, err
		}
	default:
		return svcmodel.AssessmentTransaction{}, fmt.Errorf("invalid operation type: %s", form.Operation)
	}

	return as.AssessmentTransactionService.CreateTransaction(ctx, form)
}

func (as *AssessmentService) CommitTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	tracer := log.NewDebugLogger("assessment_transaction_service").WithContext(ctx).Operation("commit_assessment_transaction").
		WithUUID("assessment_id", assessmentID).
		WithUUID("transaction_id", transactionID).
		Build()

	transaction, err := as.GetTransaction(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	if len(transaction.Inventories) == 0 {
		return NewErrInvalidRequest("cannot commit empty transaction")
	}

	// Publish the assessment and delete the draft in the same DB transaction.
	txCtx, err := as.store.NewTransactionContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to create transaction: %w", err)
	}
	defer func() {
		_, _ = store.Rollback(txCtx)
	}()

	switch transaction.Operation {
	case svcmodel.AssessmentCreate:
		filter := store.NewAssessmentQueryFilter().WithName(transaction.AssessmentName).
			WithOrgID(transaction.OrgID).WithUsername(transaction.Username)
		existing, err := as.store.Assessment().List(txCtx, filter)
		if err != nil {
			return fmt.Errorf("error listing old assessments: %w", err)
		}
		if len(existing) > 0 {
			return NewErrAssessmentDuplicateName(transaction.AssessmentName)
		}

		aggregated, err := helpers.Aggregate(transaction.Inventories)
		if err != nil {
			return fmt.Errorf("failed to aggregate inventories: %w", err)
		}

		mainInv := svcmodel.NewAssessmentInventory(uuid.New(), transaction.AssessmentID, transaction.AssessmentName, svcmodel.InventoryVersionV2, false, aggregated)

		createForm := mappers.AssessmentCreateForm{
			ID:                transaction.AssessmentID,
			Name:              transaction.AssessmentName,
			OrgID:             transaction.OrgID,
			Username:          transaction.Username,
			SourceType:        SourceTypeRvtools,
			MainInventory:     mainInv,
			SubsetInventories: transaction.Inventories,
		}

		if transaction.OwnerFirstName != "" {
			createForm.OwnerFirstName = &transaction.OwnerFirstName
		}
		if transaction.OwnerLastName != "" {
			createForm.OwnerLastName = &transaction.OwnerLastName
		}

		svcCtx := auth.NewTokenContext(txCtx, auth.User{
			Username:     transaction.Username,
			Organization: transaction.OrgID,
		})
		if _, err := as.CreateAssessment(svcCtx, createForm); err != nil {
			return err
		}

	case svcmodel.AssessmentUpdate:
		// Add the new files as subset inventories to the existing assessment. If a subset
		// with the same vCenter ID already exists, update it in place. Then re-aggregate
		// all subsets into the main inventory (is_subset=false) and persist everything
		// in a single transaction.
		// Assessment itself is updated to update the "update_at" field.
		assessment, err := as.store.Assessment().Get(txCtx, transaction.AssessmentID)
		if err != nil {
			return fmt.Errorf("failed to get assessment: %w", err)
		}

		for i := range transaction.Inventories {
			newInv := &transaction.Inventories[i]
			for _, existing := range assessment.SubsetInventories {
				if existing.IsSubset && existing.VCenterID == newInv.VCenterID {
					newInv.ID = existing.ID
					break
				}
			}
		}

		if err := as.store.Assessment().UpsertInventories(txCtx, transaction.Inventories...); err != nil {
			return fmt.Errorf("failed to upsert inventories: %w", err)
		}

		svcCtx := auth.NewTokenContext(txCtx, auth.User{
			Username:     transaction.Username,
			Organization: transaction.OrgID,
		})

		mainInv, err := as.AggregateInventories(svcCtx, transaction.AssessmentID)
		if err != nil {
			return fmt.Errorf("failed to aggregate inventories: %w", err)
		}

		if err := as.store.Assessment().UpsertInventories(txCtx, mainInv); err != nil {
			return fmt.Errorf("failed to upsert inventories: %w", err)
		}

		if _, err := as.store.Assessment().Update(txCtx, transaction.AssessmentID, &assessment.Name, nil); err != nil {
			return fmt.Errorf("failed to update assessment: %w", err)
		}

	default:
		return fmt.Errorf("invalid operation type: %s", transaction.Operation)
	}

	if err := as.deleteTransaction(txCtx, transactionID); err != nil {
		tracer.Error(err).WithString("step", "delete_transaction").WithUUID("transaction_id", transactionID).Log()
		return err
	}

	if _, err := store.Commit(txCtx); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	tracer.Step("assessment_published").
		WithUUID("transaction_id", transactionID).
		WithInt("inventory_count", len(transaction.Inventories)).
		Log()
	tracer.Success().WithUUID("transaction_id", transactionID).Log()
	return nil
}

// AssessmentFilter represents filtering options for listing assessments
type AssessmentFilter struct {
	Source   string
	SourceID string
	NameLike string
	Name     string
	IDs      []uuid.UUID
	Limit    int
	Offset   int
}

func NewAssessmentFilter() *AssessmentFilter {
	return &AssessmentFilter{}
}

func (f *AssessmentFilter) WithIDs(IDs []uuid.UUID) *AssessmentFilter {
	f.IDs = IDs
	return f
}

func (f *AssessmentFilter) WithSource(source string) *AssessmentFilter {
	f.Source = source
	return f
}

func (f *AssessmentFilter) WithSourceID(sourceID string) *AssessmentFilter {
	f.SourceID = sourceID
	return f
}

func (f *AssessmentFilter) WithNameLike(pattern string) *AssessmentFilter {
	f.NameLike = pattern
	return f
}

func (f *AssessmentFilter) WithName(name string) *AssessmentFilter {
	f.Name = name
	return f
}

func (f *AssessmentFilter) WithLimit(limit int) *AssessmentFilter {
	f.Limit = limit
	return f
}

func (as *AssessmentService) AggregateInventories(ctx context.Context, assessmentID uuid.UUID, clusterIDs ...uuid.UUID) (svcmodel.AssessmentInventory, error) {
	assessment, err := as.store.Assessment().Get(ctx, assessmentID)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return svcmodel.AssessmentInventory{}, NewErrAssessmentNotFound(assessmentID)
		}
		return svcmodel.AssessmentInventory{}, fmt.Errorf("failed to get assessment: %w", err)
	}

	aggregated, err := helpers.Aggregate(assessment.SubsetInventories)
	if err != nil {
		return svcmodel.AssessmentInventory{}, fmt.Errorf("failed to aggregate inventories: %w", err)
	}

	inventoryID := assessment.MainInventory.ID
	if inventoryID == uuid.Nil {
		inventoryID = uuid.New()
	}
	return svcmodel.NewAssessmentInventory(
		inventoryID, assessmentID, "",
		svcmodel.InventoryVersionV2, false, aggregated,
	), nil
}

func (f *AssessmentFilter) WithOffset(offset int) *AssessmentFilter {
	f.Offset = offset
	return f
}
