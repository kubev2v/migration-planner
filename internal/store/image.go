package store

import (
	"context"

	"github.com/kubev2v/migration-planner/internal/store/model"
	"gorm.io/gorm"
)

type ImageInfra interface {
	Create(ctx context.Context, imageInfra model.ImageInfra) (*model.ImageInfra, error)
	Update(ctx context.Context, imageInfra model.ImageInfra) (*model.ImageInfra, error)
	UpdateAgentVersion(ctx context.Context, sourceID string, agentVersion string) error
	UpdateAgentToken(ctx context.Context, sourceID string, agentToken string) error
	MarkOVADownloaded(ctx context.Context, sourceID string) error
}

type ImageInfraStore struct {
	db *gorm.DB
}

func NewImageInfraStore(db *gorm.DB) ImageInfra {
	return &ImageInfraStore{db: db}
}

func (i *ImageInfraStore) Create(ctx context.Context, image model.ImageInfra) (*model.ImageInfra, error) {
	if err := i.getDB(ctx).WithContext(ctx).Create(&image).Error; err != nil {
		return nil, err
	}

	return &image, nil
}

func (i *ImageInfraStore) Update(ctx context.Context, image model.ImageInfra) (*model.ImageInfra, error) {
	// Preserve fields updated independently by downloads and token provisioning.
	if err := i.getDB(ctx).WithContext(ctx).Omit("agent_version", "agent_token", "ova_downloaded").Save(&image).Error; err != nil {
		return nil, err
	}
	return &image, nil
}

// UpdateAgentVersion atomically updates only the agent_version field for a given source_id.
// This prevents race conditions when multiple concurrent downloads occur.
func (i *ImageInfraStore) UpdateAgentVersion(ctx context.Context, sourceID string, agentVersion string) error {
	result := i.getDB(ctx).WithContext(ctx).
		Model(&model.ImageInfra{}).
		Where("source_id = ?", sourceID).
		Update("agent_version", agentVersion)

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected == 0 {
		return ErrRecordNotFound
	}

	return nil
}

// UpdateAgentToken atomically updates only the agent_token field for a given source_id.
func (i *ImageInfraStore) UpdateAgentToken(ctx context.Context, sourceID string, agentToken string) error {
	result := i.getDB(ctx).WithContext(ctx).
		Model(&model.ImageInfra{}).
		Where("source_id = ?", sourceID).
		Update("agent_token", agentToken)

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected == 0 {
		return ErrRecordNotFound
	}

	return nil
}

func (i *ImageInfraStore) MarkOVADownloaded(ctx context.Context, sourceID string) error {
	result := i.getDB(ctx).WithContext(ctx).
		Model(&model.ImageInfra{}).
		Where("source_id = ?", sourceID).
		Update("ova_downloaded", true)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrRecordNotFound
	}
	return nil
}

func (i *ImageInfraStore) getDB(ctx context.Context) *gorm.DB {
	tx := FromContext(ctx)
	if tx != nil {
		return tx
	}
	return i.db
}
