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
	// transactions
	BeginTransaction(ctx context.Context, form mappers.TransactionCreateForm) (svcmodel.AssessmentTransaction, error)
	GetTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) (svcmodel.AssessmentTransaction, error)
	ListTransaction(ctx context.Context, filter *AssessmentTransactionFilter) ([]svcmodel.AssessmentTransaction, error)
	UpsertTransactionInventory(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory svcmodel.AssessmentInventory) error
	RollbackTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error
	CommitTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error
	// assessments
	ListAssessments(ctx context.Context, filter *AssessmentFilter) ([]svcmodel.AssessmentSummary, error)
	GetAssessment(ctx context.Context, id uuid.UUID) (*svcmodel.Assessment, error)
	GetClusterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID, clusterId string) (*svcmodel.InventoryData, error)
	GetVcenterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID) (*svcmodel.AssessmentInventory, error)
	DeleteVCenterInventory(ctx context.Context, assessmentID uuid.UUID, vcenterID uuid.UUID) error
	UpdateAssessment(ctx context.Context, id uuid.UUID, name *string) (*svcmodel.Assessment, error)
	DeleteAssessment(ctx context.Context, id uuid.UUID) error
	ShareAssessment(ctx context.Context, id uuid.UUID) error
	UnshareAssessment(ctx context.Context, id uuid.UUID) error
	AggregateInventories(ctx context.Context, assessmentID uuid.UUID, clusterIDs ...uuid.UUID) (svcmodel.AssessmentInventory, error)
}

const (
	SourceTypeAgent     string = "agent"
	SourceTypeInventory string = "inventory"
	SourceTypeRvtools   string = "rvtools"
)

type AssessmentService struct {
	store        store.Store
	opaValidator *opa.Validator
	accountsSvc  *AccountsService
	logger       *log.StructuredLogger
}

func NewAssessmentService(store store.Store, opaValidator *opa.Validator, accountsSvc *AccountsService) *AssessmentService {
	return &AssessmentService{
		store:        store,
		opaValidator: opaValidator,
		accountsSvc:  accountsSvc,
		logger:       log.NewDebugLogger("assessment_service"),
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
		storeFilter = storeFilter.WithName(filter.Name)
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

func (as *AssessmentService) BeginTransaction(ctx context.Context, form mappers.TransactionCreateForm) (svcmodel.AssessmentTransaction, error) {
	tracer := as.logger.WithContext(ctx).Operation("create_assessment_transaction").
		WithUUID("assessment_id", form.AssessmentID).
		WithString("assessment_name", form.AssessmentName).
		WithString("source_type", form.SourceType).
		WithString("transaction_operation", form.Operation).
		Build()

	formModel := form.ToModel()
	filter := store.NewAssessmentTransactionQueryFilter().
		WithOrgID(form.OrgID).
		WithUsername(form.Username).
		WithOperation(form.Operation)

	switch formModel.Operation {
	case svcmodel.AssessmentCreate:
		existing, err := as.store.Assessment().List(ctx, store.NewAssessmentQueryFilter().WithName(form.AssessmentName))
		if err != nil {
			return svcmodel.AssessmentTransaction{}, err
		}
		if len(existing) > 0 {
			return svcmodel.AssessmentTransaction{}, NewErrAssessmentDuplicateName(form.AssessmentName)
		}

		filter.WithAssessmentNames(form.AssessmentName)

	case svcmodel.AssessmentUpdate:
		if formModel.SourceType != SourceTypeRvtools {
			return svcmodel.AssessmentTransaction{},
				NewErrInvalidRequest(fmt.Sprintf("source type: %s doesn't support operation: %s",
					formModel.SourceType,
					svcmodel.AssessmentUpdate,
				))
		}

		if _, err := as.GetAssessment(ctx, formModel.AssessmentID); err != nil {
			return svcmodel.AssessmentTransaction{}, err
		}
		filter.WithAssessmentIDs(form.AssessmentID)

	default:
		return svcmodel.AssessmentTransaction{}, fmt.Errorf("invalid operation type: %s", formModel.Operation)
	}

	transaction, err := as.store.Transaction().Create(ctx, formModel)
	if err != nil {
		if errors.Is(err, store.ErrDuplicateKey) {
			// The store enforces a unique constraint. Reuse the existing transaction on a
			// conflict so transaction creation is idempotent.
			transactions, lookupErr := as.store.Transaction().List(ctx, filter)
			if lookupErr != nil {
				return svcmodel.AssessmentTransaction{}, fmt.Errorf("error listing transactions: %w", lookupErr)
			}
			if len(transactions) > 0 {
				transaction := transactions[0]
				tracer.Success().
					WithUUID("assessment_id", transaction.AssessmentID).
					WithUUID("transaction_id", transaction.ID).
					WithBool("reused", true).
					Log()
				return transaction, nil
			}
		}
		return svcmodel.AssessmentTransaction{}, fmt.Errorf("error creating transaction: %w", err)
	}

	// Stage any inventory that is already available at open time, keyed by source type:
	//   - agent:     read from the source store (no file upload)
	//   - inventory: the inline inventory provided on the form (manual assessments)
	//   - rvtools:   nothing here; files are uploaded and staged by the job worker
	// Built before the transaction row is created so a validation failure doesn't leak one.
	switch form.SourceType {
	case SourceTypeAgent:
		source, err := as.store.Source().Get(ctx, *form.SourceID)
		if err != nil {
			return svcmodel.AssessmentTransaction{}, err
		}

		if source.OrgID != form.OrgID || source.Username != form.Username {
			return svcmodel.AssessmentTransaction{}, NewErrAssessmentCreationForbidden(source.ID)
		}

		if source.Inventory == nil {
			return svcmodel.AssessmentTransaction{}, NewErrSourceHasNoInventory(source.ID)
		}

		mainInv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), form.AssessmentID, form.AssessmentName, false, source.Inventory)
		if err != nil {
			return svcmodel.AssessmentTransaction{}, fmt.Errorf("failed to read source inventory: %w", err)
		}
		if mainInv.VMsCount == 0 {
			return svcmodel.AssessmentTransaction{}, NewErrInventoryHasNoVMs()
		}

		inventories := []svcmodel.AssessmentInventory{mainInv}

		sourceSubsetFilter := store.NewSourceSubsetInventoryQueryFilter().BySourceID(*form.SourceID)
		sourceSubsets, err := as.store.SourceSubsetInventory().List(ctx, sourceSubsetFilter)
		if err != nil {
			return svcmodel.AssessmentTransaction{}, fmt.Errorf("failed to fetch source subset inventories: %w", err)
		}
		for _, ss := range sourceSubsets {
			inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), form.AssessmentID, ss.Name, true, ss.Inventory)
			if err != nil {
				return svcmodel.AssessmentTransaction{}, fmt.Errorf("failed to read subset inventory %q: %w", ss.Name, err)
			}
			inventories = append(inventories, inv)
		}

		if err := as.store.Transaction().UpsertInventories(ctx, transaction.ID, inventories...); err != nil {
			return svcmodel.AssessmentTransaction{}, fmt.Errorf("failed to stage inventories: %w", err)
		}

		transaction.Inventories = inventories
	case SourceTypeInventory:
		stagedInventories := []svcmodel.AssessmentInventory{*form.Inventory}

		if err := as.store.Transaction().UpsertInventories(ctx, transaction.ID, stagedInventories...); err != nil {
			return svcmodel.AssessmentTransaction{}, fmt.Errorf("failed to stage inventories: %w", err)
		}

		transaction.Inventories = stagedInventories
	}

	tracer.Success().
		WithUUID("assessment_id", transaction.AssessmentID).
		WithUUID("transaction_id", transaction.ID).
		WithBool("reused", false).
		Log()
	return *transaction, nil
}

func (as *AssessmentService) GetTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) (svcmodel.AssessmentTransaction, error) {
	transaction, err := as.store.Transaction().Get(ctx, transactionID)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return svcmodel.AssessmentTransaction{}, NewErrTransactionNotFound(transactionID)
		}
		return svcmodel.AssessmentTransaction{}, fmt.Errorf("error getting transaction: %w", err)
	}
	if transaction.AssessmentID != assessmentID {
		return svcmodel.AssessmentTransaction{}, NewErrTransactionNotFound(transactionID)
	}
	return *transaction, nil
}

func (as *AssessmentService) ListTransaction(ctx context.Context, filter *AssessmentTransactionFilter) ([]svcmodel.AssessmentTransaction, error) {
	storeFilter := store.NewAssessmentTransactionQueryFilter()
	if filter != nil {
		if filter.orgID != nil {
			storeFilter.WithOrgID(*filter.orgID)
		}
		if filter.username != nil {
			storeFilter.WithUsername(*filter.username)
		}
		if filter.AssessmentName != "" {
			storeFilter.WithAssessmentNames(filter.AssessmentName)
		}
		storeFilter.WithAssessmentIDs(filter.AssessmentIDs...)
	}

	transactions, err := as.store.Transaction().List(ctx, storeFilter)
	if err != nil {
		return nil, fmt.Errorf("error listing transactions: %w", err)
	}
	return transactions, nil
}

func (as *AssessmentService) UpsertTransactionInventory(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory svcmodel.AssessmentInventory) error {
	transaction, err := as.GetTransaction(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	for _, existing := range transaction.Inventories {
		if existing.VCenterID == inventory.VCenterID {
			inventory.ID = existing.ID
			break
		}
	}

	return as.store.Transaction().UpsertInventories(ctx, transactionID, inventory)
}

func (as *AssessmentService) RollbackTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	tracer := as.logger.WithContext(ctx).Operation("rollback_assessment_transaction").
		WithUUID("assessment_id", assessmentID).
		WithUUID("transaction_id", transactionID).
		Build()

	if _, err := as.GetTransaction(ctx, assessmentID, transactionID); err != nil {
		return err
	}

	if err := as.store.Transaction().Delete(ctx, transactionID); err != nil {
		return fmt.Errorf("failed to delete transaction: %w", err)
	}

	tracer.Success().WithUUID("transaction_id", transactionID).Log()
	return nil
}

func (as *AssessmentService) CommitTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	tracer := as.logger.WithContext(ctx).Operation("commit_assessment_transaction").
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

	switch transaction.Operation {
	case svcmodel.AssessmentCreate:
		existing, err := as.store.Assessment().List(ctx, store.NewAssessmentQueryFilter().WithName(transaction.AssessmentName))
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			return NewErrAssessmentDuplicateName(transaction.AssessmentName)
		}

		var main svcmodel.AssessmentInventory
		var subsets []svcmodel.AssessmentInventory

		switch transaction.SourceType {
		case SourceTypeRvtools:
			subsets = transaction.Inventories
			aggregated, err := helpers.Aggregate(subsets)
			if err != nil {
				return err
			}
			main = svcmodel.NewAssessmentInventory(uuid.New(), transaction.AssessmentID, transaction.AssessmentName,
				svcmodel.InventoryVersionV2, false, aggregated,
			)
		default:
			for _, inv := range transaction.Inventories {
				if inv.IsSubset {
					subsets = append(subsets, inv)
					continue
				}
				main = inv
			}
		}

		createForm := mappers.AssessmentCreateForm{
			ID:                transaction.AssessmentID,
			Name:              transaction.AssessmentName,
			OrgID:             transaction.OrgID,
			Username:          transaction.Username,
			SourceType:        transaction.SourceType,
			SourceID:          transaction.SourceID,
			MainInventory:     main,
			SubsetInventories: subsets,
		}

		if transaction.OwnerFirstName != "" {
			createForm.OwnerFirstName = &transaction.OwnerFirstName
		}
		if transaction.OwnerLastName != "" {
			createForm.OwnerLastName = &transaction.OwnerLastName
		}

		svcCtx := auth.NewTokenContext(ctx, auth.User{
			Username:     transaction.Username,
			Organization: transaction.OrgID,
		})
		if _, err := as.createAssessment(svcCtx, createForm); err != nil {
			return err
		}

	case svcmodel.AssessmentUpdate:
		// Add the new files as subset inventories to the existing assessment. If a subset
		// with the same vCenter ID already exists, update it in place. Then re-aggregate
		// all subsets into the main inventory (is_subset=false) and persist everything
		// in a single transaction.
		// Assessment itself is updated to update the "update_at" field.
		assessment, err := as.store.Assessment().Get(ctx, transaction.AssessmentID)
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

		txCtx, err := as.store.NewTransactionContext(ctx)
		if err != nil {
			return fmt.Errorf("failed to create transaction: %w", err)
		}
		defer func() {
			_, _ = store.Rollback(txCtx)
		}()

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

		if _, err := store.Commit(txCtx); err != nil {
			return fmt.Errorf("failed to commit transaction: %w", err)
		}

	default:
		return fmt.Errorf("invalid operation type: %s", transaction.Operation)
	}

	tracer.Step("assessment_published").
		WithUUID("transaction_id", transactionID).
		WithInt("inventory_count", len(transaction.Inventories)).
		Log()
	if err := as.store.Transaction().Delete(ctx, transactionID); err != nil {
		tracer.Error(err).WithString("step", "delete_transaction").WithUUID("transaction_id", transactionID).Log()
		return err
	}
	tracer.Success().WithUUID("transaction_id", transactionID).Log()
	return nil
}

// assessmentNameExists reports whether a published assessment with the given name
// already exists. It queries the store directly so it can run without an
// authenticated context (the transaction flow uses it for duplicate-name checks).
func (as *AssessmentService) assessmentNameExists(ctx context.Context, name string) (bool, error) {
	existing, err := as.store.Assessment().List(ctx, store.NewAssessmentQueryFilter().WithName(name))
	if err != nil {
		return false, err
	}
	return len(existing) > 0, nil
}

func (as *AssessmentService) createAssessment(ctx context.Context, createForm mappers.AssessmentCreateForm) (*svcmodel.Assessment, error) {
	logger := as.logger.WithContext(ctx)
	tracer := logger.Operation("create_assessment").
		WithString("org_id", createForm.OrgID).
		WithString("name", createForm.Name).
		WithString("source_type", createForm.SourceType).
		WithUUIDPtr("source_id", createForm.SourceID).
		Build()

	assessment := createForm.ToModel()
	tracer.Step("convert_form_to_model").WithUUID("assessment_id", assessment.ID).Log()
	tracer.Step("using_provided_inventories").WithInt("count", len(assessment.SubsetInventories)+1).Log()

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

// splitStagedInventories assembles the main inventory and subsets for a create
// commit. When the transaction already carries a main inventory (IsSubset=false),
// as agent and manual-inventory assessments do, it is used directly. Otherwise
// (rvtools) the staged subsets are aggregated into a fresh main inventory.
func splitStagedInventories(transaction svcmodel.AssessmentTransaction) (svcmodel.AssessmentInventory, []svcmodel.AssessmentInventory, error) {
	var main *svcmodel.AssessmentInventory
	var subsets []svcmodel.AssessmentInventory
	for i := range transaction.Inventories {
		inv := transaction.Inventories[i]
		if inv.IsSubset {
			subsets = append(subsets, inv)
			continue
		}
		if main == nil {
			m := inv
			main = &m
		}
	}

	if main != nil {
		main.AssessmentID = transaction.AssessmentID
		return *main, subsets, nil
	}

	aggregated, err := helpers.Aggregate(subsets)
	if err != nil {
		return svcmodel.AssessmentInventory{}, nil, err
	}
	return svcmodel.NewAssessmentInventory(
		uuid.New(), transaction.AssessmentID, transaction.AssessmentName,
		svcmodel.InventoryVersionV2, false, aggregated,
	), subsets, nil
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

func (f *AssessmentFilter) WithOffset(offset int) *AssessmentFilter {
	f.Offset = offset
	return f
}

// AssessmentTransactionFilter represents filtering options for listing assessment
// transactions at the service layer.
type AssessmentTransactionFilter struct {
	AssessmentIDs  []uuid.UUID
	AssessmentName string
	orgID          *string
	username       *string
}

func NewAssessmentTransactionFilter() *AssessmentTransactionFilter {
	return &AssessmentTransactionFilter{}
}

func (f *AssessmentTransactionFilter) ByAssessmentIDs(assessmentIDs ...uuid.UUID) *AssessmentTransactionFilter {
	f.AssessmentIDs = assessmentIDs
	return f
}

func (f *AssessmentTransactionFilter) ByAssessmentName(name string) *AssessmentTransactionFilter {
	f.AssessmentName = name
	return f
}
