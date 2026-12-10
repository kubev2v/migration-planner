package model

import (
	"time"

	"github.com/google/uuid"
)

type AssessmentTransaction struct {
	ID             uuid.UUID                        `gorm:"primaryKey;type:uuid;default:gen_random_uuid()"`
	AssessmentID   uuid.UUID                        `gorm:"type:VARCHAR(255);not null"`
	AssessmentName string                           `gorm:"not null"`
	OrgID          string                           `gorm:"not null"`
	Username       string                           `gorm:"type:VARCHAR(255);not null"`
	OwnerFirstName string                           `gorm:"type:VARCHAR(100);not null;default:''"`
	OwnerLastName  string                           `gorm:"type:VARCHAR(100);not null;default:''"`
	Operation      string                           `gorm:"not null"`
	SourceType     string                           `gorm:"not null"`
	SourceID       *uuid.UUID                       `gorm:"type:uuid"`
	CreatedAt      time.Time                        `gorm:"not null;default:now()"`
	ExpiresAt      time.Time                        `gorm:"not null"`
	Inventories    []AssessmentTransactionInventory `gorm:"foreignKey:TransactionID;references:ID;constraint:OnDelete:CASCADE;"`
}

func (AssessmentTransaction) TableName() string {
	return "assessment_transaction"
}

type AssessmentTransactionInventory struct {
	ID              uuid.UUID `gorm:"primaryKey;type:uuid;default:gen_random_uuid()"`
	TransactionID   uuid.UUID `gorm:"type:uuid;not null;index;uniqueIndex:assessment_transaction_inventory_transaction_vcenter_key"`
	CreatedAt       time.Time `gorm:"not null;default:now()"`
	Name            string    `gorm:"not null"`
	IsSubset        bool      `gorm:"not null;default:false"`
	VCenterID       string    `gorm:"column:vcenter_id;not null;uniqueIndex:assessment_transaction_inventory_transaction_vcenter_key"`
	VMsCount        int       `gorm:"column:vms_count;not null"`
	HostsCount      int       `gorm:"column:hosts_count;not null"`
	NetworksCount   int       `gorm:"column:networks_count;not null"`
	DatastoresCount int       `gorm:"column:datastores_count;not null"`
	Version         uint      `gorm:"type:smallint;not null;default:1"`
	Inventory       []byte    `gorm:"type:jsonb;not null"`
}

func (AssessmentTransactionInventory) TableName() string {
	return "assessment_transaction_inventory"
}
