package eventwrap

import (
	"context"
	"fmt"
	"time"

	"github.com/kubev2v/migration-planner/pkg/integrations/notification"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"

	"go.uber.org/zap"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-event-streamer/pkg/events"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
)

type EventAssessmentService struct {
	inner       service.AssessmentServicer
	store       store.Store
	outbox      *OutboxService
	accountsSvc service.AccountsServicer
}

func NewEventAssessmentService(inner service.AssessmentServicer, s store.Store, accountsSvc service.AccountsServicer) *EventAssessmentService {
	return &EventAssessmentService{inner: inner, store: s, outbox: NewOutboxService(s), accountsSvc: accountsSvc}
}

func (e *EventAssessmentService) ListAssessments(ctx context.Context, filter *service.AssessmentFilter) ([]svcmodel.AssessmentSummary, error) {
	assessments, err := e.inner.ListAssessments(ctx, filter)
	if err != nil {
		return nil, err
	}

	user := auth.MustHaveUser(ctx)
	payload := events.NewVisitorPayload(user.Username, user.Organization)
	ceBytes, err := events.BuildCloudEvent(events.VisitorEventType, payload)
	if err != nil {
		return nil, err
	}
	if err := e.outbox.Insert(ctx, EventTypeKafka, ceBytes); err != nil {
		return nil, err
	}
	return assessments, nil
}

func (e *EventAssessmentService) GetAssessment(ctx context.Context, id uuid.UUID) (*svcmodel.Assessment, error) {
	return e.inner.GetAssessment(ctx, id)
}

func (e *EventAssessmentService) GetClusterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID, clusterId string) (*svcmodel.InventoryData, error) {
	return e.inner.GetClusterInventory(ctx, assessmentId, vcenterID, clusterId)
}

func (e *EventAssessmentService) GetVcenterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID) (*svcmodel.AssessmentInventory, error) {
	return e.inner.GetVcenterInventory(ctx, assessmentId, vcenterID)
}

func (e *EventAssessmentService) CreateAssessment(ctx context.Context, createForm mappers.AssessmentCreateForm) (*svcmodel.Assessment, error) {
	accountIdentity, err := e.accountsSvc.GetAccountIdentity(ctx, createForm.OrgID)
	if err != nil {
		zap.S().Named("assessment_events_service").Warnf("failed to get account identity %v", err)
	}

	ctx, err = e.store.NewTransactionContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	assessment, err := e.inner.CreateAssessment(ctx, createForm)
	if err != nil {
		return nil, err
	}

	payload := events.NewAssessmentCreatedPayload(events.AssessmentData{
		ID:            assessment.ID.String(),
		MainInventory: mappers.ToStreamerModel(assessment.MainInventory.Inventory),
		Name:          assessment.Name,
		OrgID:         assessment.OrgID,
		OrgName:       accountIdentity.Name,
		OrgType:       accountIdentity.Type,
		Username:      assessment.Username,
		SourceType:    assessment.SourceType,
		CreatedAt:     assessment.CreatedAt,
		UpdatedAt:     assessment.UpdatedAt,
	})
	ceBytes, err := events.BuildCloudEvent(events.AssessmentCreatedEventType, payload)
	if err != nil {
		return nil, err
	}
	if err := e.outbox.Insert(ctx, EventTypeKafka, ceBytes); err != nil {
		return nil, err
	}

	if _, err := store.Commit(ctx); err != nil {
		return nil, err
	}

	return assessment, nil
}

func (e *EventAssessmentService) UpdateAssessment(ctx context.Context, id uuid.UUID, name *string) (*svcmodel.Assessment, error) {
	return e.inner.UpdateAssessment(ctx, id, name)
}

func (e *EventAssessmentService) DeleteAssessment(ctx context.Context, id uuid.UUID) error {
	ctx, err := e.store.NewTransactionContext(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	assessment, err := e.inner.GetAssessment(ctx, id)
	if err != nil {
		return err
	}

	deletedAt := time.Now().UTC()

	if err := e.inner.DeleteAssessment(ctx, id); err != nil {
		return err
	}

	payload := events.NewAssessmentDeletedPayload(assessment.ID.String(), deletedAt)
	ceBytes, err := events.BuildCloudEvent(events.AssessmentDeletedEventType, payload)
	if err != nil {
		return err
	}
	if err := e.outbox.Insert(ctx, EventTypeKafka, ceBytes); err != nil {
		return err
	}

	if _, err := store.Commit(ctx); err != nil {
		return err
	}

	return nil
}

func (e *EventAssessmentService) DeleteVCenterInventory(ctx context.Context, assessmentID, vcenterID uuid.UUID) error {
	return e.inner.DeleteVCenterInventory(ctx, assessmentID, vcenterID)
}

func (e *EventAssessmentService) ShareAssessment(ctx context.Context, id uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	ctx, err := e.store.NewTransactionContext(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	if err := e.inner.ShareAssessment(ctx, id); err != nil {
		return err
	}

	identity, err := e.accountsSvc.GetIdentity(ctx, user)
	if err != nil {
		return err
	}

	// Because of ShareAssessment success Must be a consumer with a PartnerID
	partnerID := *identity.PartnerID
	partnerGID, err := uuid.Parse(partnerID)
	if err != nil {
		return err
	}
	partner, err := e.accountsSvc.GetGroup(ctx, partnerGID)
	if err != nil {
		return err
	}

	payload := events.NewShareAssessmentPayload(user.Username, id.String(), partnerID, partner.Name)
	ceBytes, err := events.BuildCloudEvent(events.ShareAssessmentEventType, payload)
	if err != nil {
		return err
	}
	if err := e.outbox.Insert(ctx, EventTypeKafka, ceBytes); err != nil {
		return err
	}

	members, err := e.store.Accounts().ListMembers(ctx, store.NewMemberQueryFilter().ByGroupID(partnerGID))
	if err != nil {
		return err
	}

	usersByOrg := usersByOrgID(members)
	if len(usersByOrg) == 0 {
		zap.S().Warnw("skipping assessment shared notification: no partner members with a known org_id",
			"partner_id", *identity.PartnerID)
	}

	for orgID, users := range usersByOrg {
		notificationBytes, err := notification.Build(
			notification.AssessmentSharedEventType,
			orgID,
			notification.SeverityImportant,
			map[string]string{"assessment_id": id.String()},
			notification.Recipient{IgnoreUserPreferences: true, Users: users},
		)
		if err != nil {
			return fmt.Errorf("failed to build notification for shared assessment event: %w", err)
		}
		if err := e.outbox.Insert(ctx, EventTypeNotification, notificationBytes); err != nil {
			return err
		}
	}

	if _, err := store.Commit(ctx); err != nil {
		return err
	}

	return nil
}

func (e *EventAssessmentService) AggregateInventories(ctx context.Context, assessmentID uuid.UUID, clusterIDs ...uuid.UUID) (svcmodel.AssessmentInventory, error) {
	return e.inner.AggregateInventories(ctx, assessmentID, clusterIDs...)
}

func (e *EventAssessmentService) UnshareAssessment(ctx context.Context, id uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	ctx, err := e.store.NewTransactionContext(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	if err := e.inner.UnshareAssessment(ctx, id); err != nil {
		return err
	}

	payload := events.NewUnshareAssessmentPayload(user.Username, id.String())
	ceBytes, err := events.BuildCloudEvent(events.UnshareAssessmentEventType, payload)
	if err != nil {
		return err
	}
	if err := e.outbox.Insert(ctx, EventTypeKafka, ceBytes); err != nil {
		return err
	}

	if _, err := store.Commit(ctx); err != nil {
		return err
	}

	return nil
}

func (e *EventAssessmentService) CreateTransaction(ctx context.Context, form mappers.TransactionCreateForm) (svcmodel.AssessmentTransaction, error) {
	return e.inner.CreateTransaction(ctx, form)
}

func (e *EventAssessmentService) GetTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) (svcmodel.AssessmentTransaction, error) {
	return e.inner.GetTransaction(ctx, assessmentID, transactionID)
}

func (e *EventAssessmentService) ListTransactions(ctx context.Context, filter *service.AssessmentTransactionFilter) ([]svcmodel.AssessmentTransaction, error) {
	return e.inner.ListTransactions(ctx, filter)
}

func (e *EventAssessmentService) UpsertTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory svcmodel.AssessmentInventory) error {
	return e.inner.UpsertTransaction(ctx, assessmentID, transactionID, inventory)
}

func (e *EventAssessmentService) RollbackTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	return e.inner.RollbackTransaction(ctx, assessmentID, transactionID)
}

func (e *EventAssessmentService) CommitTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	transaction, err := e.inner.GetTransaction(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	if transaction.Operation != svcmodel.AssessmentCreate {
		return e.inner.CommitTransaction(ctx, assessmentID, transactionID)
	}

	accountIdentity, err := e.accountsSvc.GetAccountIdentity(ctx, transaction.OrgID)
	if err != nil {
		zap.S().Named("assessment_events_service").Warnf("failed to get account identity %v", err)
	}

	txCtx, err := e.store.NewTransactionContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to create transaction: %w", err)
	}
	defer func() {
		_, _ = store.Rollback(txCtx)
	}()

	if err := e.inner.CommitTransaction(txCtx, assessmentID, transactionID); err != nil {
		return err
	}

	assessment, err := e.inner.GetAssessment(txCtx, assessmentID)
	if err != nil {
		return err
	}

	payload := events.NewAssessmentCreatedPayload(events.AssessmentData{
		ID:            assessment.ID.String(),
		MainInventory: mappers.ToStreamerModel(assessment.MainInventory.Inventory),
		Name:          assessment.Name,
		OrgID:         assessment.OrgID,
		OrgName:       accountIdentity.Name,
		OrgType:       accountIdentity.Type,
		Username:      assessment.Username,
		SourceType:    assessment.SourceType,
		CreatedAt:     assessment.CreatedAt,
		UpdatedAt:     assessment.UpdatedAt,
	})
	ceBytes, err := events.BuildCloudEvent(events.AssessmentCreatedEventType, payload)
	if err != nil {
		return err
	}

	if err := e.outbox.Insert(txCtx, EventTypeKafka, ceBytes); err != nil {
		return err
	}

	if _, err := store.Commit(txCtx); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}
