package store

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/store/mappers"
	storemodel "github.com/kubev2v/migration-planner/internal/store/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type AssessmentTransaction interface {
	Create(ctx context.Context, inventory model.AssessmentTransaction) (*model.AssessmentTransaction, error)
	Get(ctx context.Context, transactionID uuid.UUID) (*model.AssessmentTransaction, error)
	List(ctx context.Context, filter *AssessmentTransactionQueryFilter) ([]model.AssessmentTransaction, error)
	UpsertInventories(ctx context.Context, transactionID uuid.UUID, inventories ...model.AssessmentInventory) error
	Delete(ctx context.Context, transactionID uuid.UUID) error
	DeleteInventory(ctx context.Context, transactionID uuid.UUID, vcenterID string) error
	DeleteExpired(ctx context.Context) error
}

type AssessmentTransactionStore struct {
	db *gorm.DB
}

var (
	_ AssessmentTransaction = (*AssessmentTransactionStore)(nil)
)

func NewAssessmentTransactionStore(db *gorm.DB) AssessmentTransaction {
	return &AssessmentTransactionStore{db: db}
}

func (s *AssessmentTransactionStore) Create(ctx context.Context, input model.AssessmentTransaction) (*model.AssessmentTransaction, error) {
	stored, err := mappers.AssessmentTransactionToStore(input)
	if err != nil {
		return nil, err
	}
	if err := s.getDB(ctx).Create(&stored).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return nil, ErrDuplicateKey
		}
		return nil, err
	}
	return s.Get(ctx, stored.ID)
}

func (s *AssessmentTransactionStore) Get(ctx context.Context, transactionID uuid.UUID) (*model.AssessmentTransaction, error) {
	var stored storemodel.AssessmentTransaction

	if err := s.getDB(ctx).Preload("Inventories", func(db *gorm.DB) *gorm.DB {
		return db.Where("transaction_id = ?", transactionID).Order("created_at, id")
	}).First(&stored, "id = ?", transactionID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrRecordNotFound
		}
		return nil, err
	}
	result, err := mappers.AssessmentTransactionFromStore(&stored)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *AssessmentTransactionStore) List(ctx context.Context, filter *AssessmentTransactionQueryFilter) ([]model.AssessmentTransaction, error) {
	var stored []storemodel.AssessmentTransaction
	query := s.getDB(ctx).Order("created_at DESC").Preload("Inventories", func(db *gorm.DB) *gorm.DB {
		return db.Order("created_at, id")
	})
	if filter != nil {
		for _, apply := range filter.QueryFn {
			query = apply(query)
		}
	}
	if err := query.Find(&stored).Error; err != nil {
		return nil, err
	}

	transactions := make([]model.AssessmentTransaction, 0, len(stored))
	for i := range stored {
		transaction, err := mappers.AssessmentTransactionFromStore(&stored[i])
		if err != nil {
			return nil, err
		}
		transactions = append(transactions, transaction)
	}
	return transactions, nil
}

func (s *AssessmentTransactionStore) Delete(ctx context.Context, transactionID uuid.UUID) error {
	return s.getDB(ctx).Where("id = ?", transactionID).
		Delete(&storemodel.AssessmentTransaction{}).Error
}

func (s *AssessmentTransactionStore) DeleteExpired(ctx context.Context) error {
	// TODO(spike): Consider moving expiry cleanup to pg_cron or another scheduler.
	return s.getDB(ctx).Where("expires_at <= statement_timestamp()").
		Delete(&storemodel.AssessmentTransaction{}).Error
}

func (s *AssessmentTransactionStore) UpsertInventories(ctx context.Context, transactionID uuid.UUID, inventories ...model.AssessmentInventory) error {
	if len(inventories) == 0 {
		return nil
	}
	stored := make([]storemodel.AssessmentTransactionInventory, 0, len(inventories))
	for _, inventory := range inventories {
		row, err := mappers.AssessmentTransactionInventoryToStore(inventory, transactionID)
		if err != nil {
			return err
		}
		stored = append(stored, row)
	}
	return s.getDB(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "transaction_id"}, {Name: "vcenter_id"}},
		UpdateAll: true,
	}).Create(&stored).Error
}

func (s *AssessmentTransactionStore) DeleteInventory(ctx context.Context, transactionID uuid.UUID, vcenterID string) error {
	return s.getDB(ctx).Where("transaction_id = ? AND vcenter_id = ?", transactionID, vcenterID).
		Delete(&storemodel.AssessmentTransactionInventory{}).Error
}

func (s *AssessmentTransactionStore) getDB(ctx context.Context) *gorm.DB {
	if db := FromContext(ctx); db != nil {
		return db.WithContext(ctx)
	}
	return s.db.WithContext(ctx)
}
