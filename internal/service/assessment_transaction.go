package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/service/helpers"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	storemodel "github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/log"
)

type AssessmentTransactionServicer interface {
	Create(ctx context.Context, form mappers.TransactionCreateForm) (model.AssessmentTransaction, error)
	Get(ctx context.Context, assessmentID, transactionID uuid.UUID) (model.AssessmentTransaction, error)
	List(ctx context.Context, filter *AssessmentTransactionFilter) ([]model.AssessmentTransaction, error)
	Upsert(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory model.AssessmentInventory) error
	Rollback(ctx context.Context, assessmentID, transactionID uuid.UUID) error
	Commit(ctx context.Context, assessmentID, transactionID uuid.UUID) error
}

type AssessmentTransactionService struct {
	inner  AssessmentServicer
	store  store.Store
	logger *log.StructuredLogger
}

func NewAssessmentTransactionService(inner AssessmentServicer, store store.Store) *AssessmentTransactionService {
	return &AssessmentTransactionService{
		inner:  inner,
		store:  store,
		logger: log.NewDebugLogger("assessment_transaction_service"),
	}
}

func (a *AssessmentTransactionService) Create(ctx context.Context, form mappers.TransactionCreateForm) (model.AssessmentTransaction, error) {
	tracer := a.logger.WithContext(ctx).Operation("create_assessment_transaction").
		WithUUID("assessment_id", form.AssessmentID).
		WithString("assessment_name", form.AssessmentName).
		WithString("transaction_operation", form.Operation).
		Build()

	formModel := form.ToModel()
	filter := store.NewAssessmentTransactionQueryFilter().
		WithOrgID(form.OrgID).
		WithUsername(form.Username).
		WithOperation(form.Operation)

	switch formModel.Operation {
	case model.AssessmentCreate:
		old, err := a.inner.ListAssessments(ctx, NewAssessmentFilter().WithName(form.AssessmentName))
		if err != nil {
			return model.AssessmentTransaction{}, fmt.Errorf("error listing old assessments: %w", err)
		}
		if len(old) > 0 {
			return model.AssessmentTransaction{}, NewErrAssessmentDuplicateName(form.AssessmentName)
		}
		filter.WithAssessmentNames(form.AssessmentName)

	case model.AssessmentUpdate:
		if _, err := a.inner.GetAssessment(ctx, formModel.AssessmentID); err != nil {
			return model.AssessmentTransaction{}, err
		}
		filter.WithAssessmentIDs(form.AssessmentID)

	default:
		return model.AssessmentTransaction{}, fmt.Errorf("invalid operation type: %s", formModel.Operation)
	}

	transaction, err := a.store.Transaction().Create(ctx, formModel)
	if err != nil {
		if errors.Is(err, store.ErrDuplicateKey) {
			// The store enforces a unique constraint. Reuse the existing transaction on a
			// conflict so transaction creation is idempotent.
			transactions, lookupErr := a.store.Transaction().List(ctx, filter)
			if lookupErr != nil {
				return model.AssessmentTransaction{}, fmt.Errorf("error listing transactions: %w", lookupErr)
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
		return model.AssessmentTransaction{}, fmt.Errorf("error creating transaction: %w", err)
	}

	tracer.Success().
		WithUUID("assessment_id", transaction.AssessmentID).
		WithUUID("transaction_id", transaction.ID).
		WithBool("reused", false).
		Log()
	return *transaction, nil
}

func (a *AssessmentTransactionService) Get(ctx context.Context, assessmentID, transactionID uuid.UUID) (model.AssessmentTransaction, error) {
	transaction, err := a.store.Transaction().Get(ctx, transactionID)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return model.AssessmentTransaction{}, NewErrTransactionNotFound(transactionID)
		}
		return model.AssessmentTransaction{}, fmt.Errorf("error getting transaction: %w", err)
	}
	if transaction.AssessmentID != assessmentID {
		return model.AssessmentTransaction{}, NewErrTransactionNotFound(transactionID)
	}
	return *transaction, nil
}

func (a *AssessmentTransactionService) List(ctx context.Context, filter *AssessmentTransactionFilter) ([]model.AssessmentTransaction, error) {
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

	transactions, err := a.store.Transaction().List(ctx, storeFilter)
	if err != nil {
		return nil, fmt.Errorf("error listing transactions: %w", err)
	}
	return transactions, nil
}

func (a *AssessmentTransactionService) Upsert(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory model.AssessmentInventory) error {
	transaction, err := a.Get(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	for _, existing := range transaction.Inventories {
		if existing.VCenterID == inventory.VCenterID {
			inventory.ID = existing.ID
			break
		}
	}

	return a.store.Transaction().UpsertInventories(ctx, transactionID, inventory)
}

func (a *AssessmentTransactionService) Rollback(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	tracer := a.logger.WithContext(ctx).Operation("rollback_assessment_transaction").
		WithUUID("assessment_id", assessmentID).
		WithUUID("transaction_id", transactionID).
		Build()

	_, err := a.Get(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	if err := a.store.Transaction().Delete(ctx, transactionID); err != nil {
		return fmt.Errorf("failed to delete transaction: %w", err)
	}

	tracer.Success().WithUUID("transaction_id", transactionID).Log()
	return nil
}

func (a *AssessmentTransactionService) Commit(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	tracer := a.logger.WithContext(ctx).Operation("commit_assessment_transaction").
		WithUUID("assessment_id", assessmentID).
		WithUUID("transaction_id", transactionID).
		Build()

	transaction, err := a.Get(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	if len(transaction.Inventories) == 0 {
		return NewErrInvalidRequest("cannot commit empty transaction")
	}

	switch transaction.Operation {
	case model.AssessmentCreate:
		old, err := a.inner.ListAssessments(ctx, NewAssessmentFilter().WithName(transaction.AssessmentName))
		if err != nil {
			return fmt.Errorf("error listing old assessments: %w", err)
		}
		if len(old) > 0 {
			return NewErrAssessmentDuplicateName(transaction.AssessmentName)
		}

		aggregated, err := helpers.Aggregate(transaction.Inventories)
		if err != nil {
			return fmt.Errorf("failed to aggregate inventories: %w", err)
		}

		mainInv := model.NewAssessmentInventory(uuid.New(), transaction.AssessmentID, transaction.AssessmentName, model.InventoryVersionV2, false, aggregated)

		createForm := mappers.AssessmentCreateForm{
			ID:                transaction.AssessmentID,
			Name:              transaction.AssessmentName,
			OrgID:             transaction.OrgID,
			Username:          transaction.Username,
			SourceType:        "rvtools",
			MainInventory:     mainInv,
			SubsetInventories: transaction.Inventories,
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
		if _, err := a.inner.CreateAssessment(svcCtx, createForm); err != nil {
			return err
		}

	case model.AssessmentUpdate:
		// Add the new files as subset inventories to the existing assessment. If a subset
		// with the same vCenter ID already exists, update it in place. Then re-aggregate
		// all subsets into the main inventory (is_subset=false) and persist everything
		// in a single transaction.
		// Assessment itself is updated to update the "update_at" field.
		assessment, err := a.store.Assessment().Get(ctx, transaction.AssessmentID)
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

		txCtx, err := a.store.NewTransactionContext(ctx)
		if err != nil {
			return fmt.Errorf("failed to create transaction: %w", err)
		}
		defer func() {
			_, _ = store.Rollback(txCtx)
		}()

		if err := a.store.Assessment().UpsertInventories(txCtx, transaction.Inventories...); err != nil {
			return fmt.Errorf("failed to upsert inventories: %w", err)
		}

		svcCtx := auth.NewTokenContext(txCtx, auth.User{
			Username:     transaction.Username,
			Organization: transaction.OrgID,
		})

		mainInv, err := a.inner.AggregateInventories(svcCtx, transaction.AssessmentID)
		if err != nil {
			return fmt.Errorf("failed to aggregate inventories: %w", err)
		}

		if err := a.store.Assessment().UpsertInventories(txCtx, mainInv); err != nil {
			return fmt.Errorf("failed to upsert inventories: %w", err)
		}

		if _, err := a.store.Assessment().Update(txCtx, transaction.AssessmentID, &assessment.Name, nil); err != nil {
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
	if err := a.store.Transaction().Delete(ctx, transactionID); err != nil {
		tracer.Error(err).WithString("step", "delete_transaction").WithUUID("transaction_id", transactionID).Log()
		return err
	}
	tracer.Success().WithUUID("transaction_id", transactionID).Log()
	return nil
}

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

type AuthzAssessmentTransactionService struct {
	AssessmentTransactionServicer
	store store.Store
}

func NewAuthzAssessmentTransactionService(inner AssessmentTransactionServicer, store store.Store) *AuthzAssessmentTransactionService {
	return &AuthzAssessmentTransactionService{AssessmentTransactionServicer: inner, store: store}
}

func (a *AuthzAssessmentTransactionService) Create(ctx context.Context, form mappers.TransactionCreateForm) (model.AssessmentTransaction, error) {
	user := auth.MustHaveUser(ctx)
	if user.Organization != form.OrgID || user.Username != form.Username {
		return model.AssessmentTransaction{}, NewErrForbidden("assessment", form.AssessmentID.String())
	}

	if model.AssessmentOperation(form.Operation) == model.AssessmentUpdate {
		_, err := a.store.Assessment().Get(ctx, form.AssessmentID)
		if errors.Is(err, store.ErrRecordNotFound) {
			return model.AssessmentTransaction{}, NewErrAssessmentNotFound(form.AssessmentID)
		}
		if err != nil {
			return model.AssessmentTransaction{}, fmt.Errorf("failed to get assessment: %w", err)
		}
		resource, err := a.store.Authz().GetPermissions(ctx, user.Username, storemodel.NewAssessmentResource(form.AssessmentID.String()))
		if err != nil {
			return model.AssessmentTransaction{}, fmt.Errorf("failed to get assessment permissions: %w", err)
		}
		if !storemodel.EditPermission.In(resource.Permissions) {
			return model.AssessmentTransaction{}, NewErrForbidden("assessment", form.AssessmentID.String())
		}
	}

	return a.AssessmentTransactionServicer.Create(ctx, form)
}

func (a *AuthzAssessmentTransactionService) Get(ctx context.Context, assessmentID, transactionID uuid.UUID) (model.AssessmentTransaction, error) {
	transaction, err := a.AssessmentTransactionServicer.Get(ctx, assessmentID, transactionID)
	if err != nil {
		return model.AssessmentTransaction{}, err
	}

	user := auth.MustHaveUser(ctx)

	if user.Organization != transaction.OrgID || user.Username != transaction.Username {
		return model.AssessmentTransaction{}, NewErrForbidden("transaction", transaction.ID.String())
	}

	return transaction, nil
}

func (a *AuthzAssessmentTransactionService) List(ctx context.Context, filter *AssessmentTransactionFilter) ([]model.AssessmentTransaction, error) {
	user := auth.MustHaveUser(ctx)
	var scopedFilter AssessmentTransactionFilter
	if filter != nil {
		scopedFilter = *filter
	}
	scopedFilter.orgID = &user.Organization
	scopedFilter.username = &user.Username
	return a.AssessmentTransactionServicer.List(ctx, &scopedFilter)
}

func (a *AuthzAssessmentTransactionService) Upsert(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory model.AssessmentInventory) error {
	transaction, err := a.Get(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	user := auth.MustHaveUser(ctx)

	if transaction.Operation == model.AssessmentUpdate {
		_, err := a.store.Assessment().Get(ctx, assessmentID)
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrAssessmentNotFound(assessmentID)
		}
		if err != nil {
			return fmt.Errorf("failed to get assessment: %w", err)
		}

		resource, err := a.store.Authz().GetPermissions(ctx, user.Username, storemodel.NewAssessmentResource(assessmentID.String()))
		if err != nil {
			return fmt.Errorf("failed to get assessment permissions: %w", err)
		}
		if !storemodel.EditPermission.In(resource.Permissions) {
			return NewErrForbidden("assessment", assessmentID.String())
		}
	}

	return a.AssessmentTransactionServicer.Upsert(ctx, assessmentID, transactionID, inventory)
}

func (a *AuthzAssessmentTransactionService) Rollback(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	if _, err := a.Get(ctx, assessmentID, transactionID); err != nil {
		return err
	}
	return a.AssessmentTransactionServicer.Rollback(ctx, assessmentID, transactionID)
}

func (a *AuthzAssessmentTransactionService) Commit(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	transaction, err := a.Get(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	user := auth.MustHaveUser(ctx)

	if transaction.Operation == model.AssessmentUpdate {
		_, err := a.store.Assessment().Get(ctx, assessmentID)
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrAssessmentNotFound(assessmentID)
		}
		if err != nil {
			return fmt.Errorf("failed to get assessment: %w", err)
		}

		resource, err := a.store.Authz().GetPermissions(ctx, user.Username, storemodel.NewAssessmentResource(assessmentID.String()))
		if err != nil {
			return fmt.Errorf("failed to get assessment permissions: %w", err)
		}
		if !storemodel.EditPermission.In(resource.Permissions) {
			return NewErrForbidden("assessment", assessmentID.String())
		}
	}

	return a.AssessmentTransactionServicer.Commit(ctx, assessmentID, transactionID)
}
