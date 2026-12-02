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
	"github.com/kubev2v/migration-planner/pkg/log"
)

type AssessmentTransactionServicer interface {
	Create(ctx context.Context, form mappers.TransactionCreateForm) (model.CreateTransactionResponse, error)
	Get(ctx context.Context, transactionID uuid.UUID) (model.AssessmentTransaction, error)
	List(ctx context.Context, filter *AssessmentTransactionFilter) ([]model.AssessmentTransaction, error)
	Rollback(ctx context.Context, transactionID uuid.UUID) error
	Commit(ctx context.Context, transactionID uuid.UUID) error
}

type AssessmentTransactionService struct {
	inner  AssessmentServicer
	jobs   *JobService
	store  store.Store
	logger *log.StructuredLogger
}

func NewAssessmentTransactionService(inner AssessmentServicer, jobs *JobService, store store.Store) *AssessmentTransactionService {
	return &AssessmentTransactionService{
		inner:  inner,
		jobs:   jobs,
		store:  store,
		logger: log.NewDebugLogger("assessment_transaction_service"),
	}
}

func (a *AssessmentTransactionService) Create(ctx context.Context, form mappers.TransactionCreateForm) (model.CreateTransactionResponse, error) {
	transactions, err := a.List(ctx, NewAssessmentTransactionFilter().ByAssessmentIDs(form.AssessmentID))
	if err != nil {
		return model.CreateTransactionResponse{}, err
	}

	if len(transactions) > 0 {
		// Only one open transaction allowed per assessment, enforced by DB constraints
		return model.CreateTransactionResponse{
			Transaction:        transactions[0],
			IsTransactionExist: true,
		}, nil
	}

	if model.AssessmentOperation(form.Operation) == model.AssessmentCreate {
		old, err := a.inner.ListAssessments(ctx, NewAssessmentFilter().WithName(form.AssessmentName))
		if err != nil {
			return model.CreateTransactionResponse{}, fmt.Errorf("error listing old assessments: %w", err)
		}
		if len(old) > 0 {
			return model.CreateTransactionResponse{}, NewErrAssessmentDuplicateName(form.AssessmentName)
		}

		t, err := a.List(ctx, NewAssessmentTransactionFilter().ByAssessmentName(form.AssessmentName))
		if err != nil {
			return model.CreateTransactionResponse{}, fmt.Errorf("error listing opened transactions: %w", err)
		}

		if len(t) > 0 {
			return model.CreateTransactionResponse{}, NewErrTransactionDuplicateName(form.AssessmentName)
		}
	}

	transaction, err := a.store.Transaction().Create(ctx, form.ToModel())
	if err != nil {
		return model.CreateTransactionResponse{}, fmt.Errorf("error creating transaction: %w", err)
	}

	return model.CreateTransactionResponse{
		Transaction:        *transaction,
		IsTransactionExist: true,
	}, nil
}

func (a *AssessmentTransactionService) Get(ctx context.Context, id uuid.UUID) (model.AssessmentTransaction, error) {
	transaction, err := a.store.Transaction().Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return model.AssessmentTransaction{}, NewErrTransactionNotFound(id)
		}
		return model.AssessmentTransaction{}, fmt.Errorf("error getting transaction: %w", err)
	}

	return *transaction, nil
}

func (a *AssessmentTransactionService) List(ctx context.Context, filter *AssessmentTransactionFilter) ([]model.AssessmentTransaction, error) {
	storeFilter := store.NewAssessmentTransactionQueryFilter()
	if filter != nil {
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

func (a *AssessmentTransactionService) Rollback(ctx context.Context, id uuid.UUID) error {
	transaction, err := a.store.Transaction().Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrTransactionNotFound(id)
		}
		return fmt.Errorf("failed to get transaction: %w", err)
	}

	// Rollback deletes the transaction, so stop any job still processing for it first.
	if err := a.cancelJobs(ctx, *transaction); err != nil {
		return fmt.Errorf("failed to cancel jobs: %w", err)
	}

	if err := a.store.Transaction().Delete(ctx, id); err != nil {
		return fmt.Errorf("failed to delete transaction: %w", err)
	}

	return nil

}

func (a *AssessmentTransactionService) Commit(ctx context.Context, id uuid.UUID) error {
	transaction, err := a.store.Transaction().Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return NewErrTransactionNotFound(id)
		}
		return fmt.Errorf("failed to get transaction: %w", err)
	}

	// Commit publishes the inventories that have already finished and then deletes the
	// transaction, so stop any job still processing for it first.
	if err := a.cancelJobs(ctx, *transaction); err != nil {
		return fmt.Errorf("failed to cancel jobs: %w", err)
	}

	if len(transaction.Inventories) == 0 {
		// commiting without waiting for jobs to finish or all jobs failed
		return a.store.Transaction().Delete(ctx, id)
	}

	switch transaction.Operation {
	case model.AssessmentCreate:
		old, err := a.inner.ListAssessments(ctx, NewAssessmentFilter().WithName(transaction.AssessmentName))
		if err != nil {
			return fmt.Errorf("error listing old assessments: %w", err)
		}
		if len(old) > 0 {
			return fmt.Errorf("assessment name %s already exist", transaction.AssessmentName)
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

		if transaction.FirstName != "" {
			createForm.OwnerFirstName = &transaction.FirstName
		}
		if transaction.LastName != "" {
			createForm.OwnerLastName = &transaction.LastName
		}

		svcCtx := auth.NewTokenContext(ctx, auth.User{
			Username:     transaction.Username,
			Organization: transaction.OrgID,
		})
		if _, err := a.inner.CreateAssessment(svcCtx, createForm); err != nil {
			return fmt.Errorf("failed to create assessment: %w", err)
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

	return a.store.Transaction().Delete(ctx, id)
}

// cancelJobs cancels every job attached to the transaction that is not already in a terminal state.
func (a *AssessmentTransactionService) cancelJobs(ctx context.Context, transaction model.AssessmentTransaction) error {
	jobs, err := a.jobs.ListJobs(ctx, NewJobFilter().WithTransactionID(transaction.ID))
	if err != nil {
		return err
	}

	for i := range jobs {
		if _, err := a.jobs.CancelJob(ctx, jobs[i].ID, transaction.OrgID, transaction.Username); err != nil {
			return err
		}
	}

	return nil
}

type AssessmentTransactionFilter struct {
	AssessmentIDs  []uuid.UUID
	AssessmentName string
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
