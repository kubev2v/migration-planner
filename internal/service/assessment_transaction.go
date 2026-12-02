package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/pkg/log"
)

type AssessmentTransactionServicer interface {
	CreateTransaction(ctx context.Context, form mappers.TransactionCreateForm) (model.AssessmentTransaction, error)
	GetTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) (model.AssessmentTransaction, error)
	ListTransactions(ctx context.Context, filter *AssessmentTransactionFilter) ([]model.AssessmentTransaction, error)
	UpsertTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory model.AssessmentInventory) error
	RollbackTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error
	CommitTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error
}

type AssessmentTransactionService struct {
	store store.Store
}

func NewAssessmentTransactionService(store store.Store) *AssessmentTransactionService {
	return &AssessmentTransactionService{store: store}
}

func (a *AssessmentTransactionService) CreateTransaction(ctx context.Context, form mappers.TransactionCreateForm) (model.AssessmentTransaction, error) {
	tracer := log.NewDebugLogger("assessment_transaction_service").WithContext(ctx).Operation("create_assessment_transaction").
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
		filter.WithAssessmentNames(form.AssessmentName)

	case model.AssessmentUpdate:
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

func (a *AssessmentTransactionService) GetTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) (model.AssessmentTransaction, error) {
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

func (a *AssessmentTransactionService) ListTransactions(ctx context.Context, filter *AssessmentTransactionFilter) ([]model.AssessmentTransaction, error) {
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

func (a *AssessmentTransactionService) UpsertTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory model.AssessmentInventory) error {
	transaction, err := a.GetTransaction(ctx, assessmentID, transactionID)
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

func (a *AssessmentTransactionService) RollbackTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	tracer := log.NewDebugLogger("assessment_transaction_service").WithContext(ctx).Operation("rollback_assessment_transaction").
		WithUUID("assessment_id", assessmentID).
		WithUUID("transaction_id", transactionID).
		Build()

	_, err := a.GetTransaction(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	if err := a.deleteTransaction(ctx, transactionID); err != nil {
		return fmt.Errorf("failed to delete transaction: %w", err)
	}

	tracer.Success().WithUUID("transaction_id", transactionID).Log()
	return nil
}

func (a *AssessmentTransactionService) deleteTransaction(ctx context.Context, transactionID uuid.UUID) error {
	return a.store.Transaction().Delete(ctx, transactionID)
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
