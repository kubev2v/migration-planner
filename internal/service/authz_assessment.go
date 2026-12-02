package service

import (
	"context"
	"fmt"
	"slices"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	storemappers "github.com/kubev2v/migration-planner/internal/store/mappers"
	"github.com/kubev2v/migration-planner/internal/store/model"
)

type AuthzAssessmentService struct {
	inner       AssessmentServicer
	store       store.Store
	accountsSrv *AccountsService
}

func NewAuthzAssessmentService(inner AssessmentServicer, s store.Store, accountsSrv *AccountsService) AssessmentServicer {
	return &AuthzAssessmentService{inner: inner, store: s, accountsSrv: accountsSrv}
}

func (a *AuthzAssessmentService) ListAssessments(ctx context.Context, filter *AssessmentFilter) ([]svcmodel.AssessmentSummary, error) {
	user := auth.MustHaveUser(ctx)

	identity, err := a.accountsSrv.GetIdentity(ctx, user)
	if err != nil {
		return []svcmodel.AssessmentSummary{}, err
	}

	resources, err := a.store.Authz().ListResources(ctx, user.Username, model.AssessmentResource)
	if err != nil {
		return nil, fmt.Errorf("authz: failed to list resources: %w", err)
	}

	if len(resources) == 0 {
		return []svcmodel.AssessmentSummary{}, nil
	}

	permsByID := make(map[string][]svcmodel.Permission, len(resources))
	ids := make([]uuid.UUID, 0, len(resources))
	for _, r := range resources {
		id, err := uuid.Parse(r.ID)
		if err != nil {
			continue
		}
		ids = append(ids, id)
		permsByID[r.ID] = storemappers.PermissionsFromStore(r.Permissions)
	}

	if filter == nil {
		filter = NewAssessmentFilter()
	}
	filter.WithIDs(ids)

	assessments, err := a.inner.ListAssessments(ctx, filter)
	if err != nil {
		return nil, err
	}

	var ownedIDs []string
	for i, assessment := range assessments {
		assessments[i].Permissions = permsByID[assessment.ID.String()]
		if assessment.Username == user.Username {
			ownedIDs = append(ownedIDs, assessment.ID.String())
		}
	}

	var relsByID map[string][]model.Relationship
	if len(ownedIDs) > 0 {
		relsByID, err = a.store.Authz().ListBulkRelationship(ctx, ownedIDs)
		if err != nil {
			return nil, fmt.Errorf("authz: failed to list relationships: %w", err)
		}
	}

	for i, assessment := range assessments {
		if assessment.Username == user.Username {
			sharingM, err := a.buildOwnerSharing(ctx, relsByID[assessment.ID.String()])
			if err != nil {
				return nil, err
			}
			assessments[i].Sharing = sharingM
			assessments[i].Permissions = slices.DeleteFunc(assessments[i].Permissions, func(s svcmodel.Permission) bool {
				if identity.Kind == KindRegular || identity.Kind == KindPartner {
					return s == svcmodel.SharePermission || s == svcmodel.EditPermission
				}
				return s == svcmodel.EditPermission
			})
		} else {
			ownerName := ""
			if assessment.OwnerFirstName != nil && assessment.OwnerLastName != nil {
				ownerName = fmt.Sprintf("%s %s", *assessment.OwnerFirstName, *assessment.OwnerLastName)
			}
			assessments[i].Sharing = a.buildViewerSharing(ownerName, assessment.Username)
		}
	}

	// per design, the regular user cannot share so remove the permission
	return assessments, nil
}

func (a *AuthzAssessmentService) GetAssessment(ctx context.Context, id uuid.UUID) (*svcmodel.Assessment, error) {
	user := auth.MustHaveUser(ctx)

	assessment, err := a.inner.GetAssessment(ctx, id)
	if err != nil {
		return nil, err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(id.String()))
	if err != nil {
		return nil, fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	permissions := storemappers.PermissionsFromStore(resource.Permissions)
	if !svcmodel.ReadPermission.In(permissions) {
		return nil, NewErrForbidden("assessment", id.String())
	}

	assessment.Permissions = permissions

	if assessment.Username == user.Username {
		rels, err := a.store.Authz().ListRelationships(ctx, model.NewAssessmentResource(id.String()))
		if err != nil {
			return nil, fmt.Errorf("authz: failed to list relationships: %w", err)
		}
		sharingM, err := a.buildOwnerSharing(ctx, rels)
		if err != nil {
			return nil, err
		}
		assessment.Sharing = sharingM

		identity, err := a.accountsSrv.GetIdentity(ctx, user)
		if err != nil {
			return nil, err
		}
		assessment.Permissions = slices.DeleteFunc(assessment.Permissions, func(s svcmodel.Permission) bool {
			if identity.Kind == KindRegular || identity.Kind == KindPartner {
				return s == svcmodel.SharePermission || s == svcmodel.EditPermission
			}
			return s == svcmodel.EditPermission
		})
	} else {
		ownerName := ""
		if assessment.OwnerFirstName != nil && assessment.OwnerLastName != nil {
			ownerName = fmt.Sprintf("%s %s", *assessment.OwnerFirstName, *assessment.OwnerLastName)
		}
		assessment.Sharing = a.buildViewerSharing(ownerName, assessment.Username)
	}

	return assessment, nil
}

func (a *AuthzAssessmentService) GetClusterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID, clusterId string) (*svcmodel.InventoryData, error) {
	user := auth.MustHaveUser(ctx)

	if _, err := a.inner.GetAssessment(ctx, assessmentId); err != nil {
		return nil, err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(assessmentId.String()))
	if err != nil {
		return nil, fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	if !model.ReadPermission.In(resource.Permissions) {
		return nil, NewErrForbidden("assessment", assessmentId.String())
	}

	return a.inner.GetClusterInventory(ctx, assessmentId, vcenterID, clusterId)
}

func (a *AuthzAssessmentService) GetVcenterInventory(ctx context.Context, assessmentId, vcenterID uuid.UUID) (*svcmodel.AssessmentInventory, error) {
	user := auth.MustHaveUser(ctx)

	if _, err := a.inner.GetAssessment(ctx, assessmentId); err != nil {
		return nil, err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(assessmentId.String()))
	if err != nil {
		return nil, fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	if !model.ReadPermission.In(resource.Permissions) {
		return nil, NewErrForbidden("assessment", assessmentId.String())
	}

	return a.inner.GetVcenterInventory(ctx, assessmentId, vcenterID)
}

func (a *AuthzAssessmentService) CreateAssessment(ctx context.Context, createForm mappers.AssessmentCreateForm) (*svcmodel.Assessment, error) {
	user := auth.MustHaveUser(ctx)

	ctx, err := a.store.NewTransactionContext(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	assessment, err := a.inner.CreateAssessment(ctx, createForm)
	if err != nil {
		return nil, err
	}

	updates := store.NewRelationshipBuilder().
		With(model.NewAssessmentResource(assessment.ID.String()), model.OwnerRelation, model.NewUserSubject(user.Username)).
		Build()

	if err := a.store.Authz().WriteRelationships(ctx, updates); err != nil {
		return nil, fmt.Errorf("authz: failed to write owner relation: %w", err)
	}

	if _, err := store.Commit(ctx); err != nil {
		return nil, err
	}

	return assessment, nil
}

func (a *AuthzAssessmentService) UpdateAssessment(ctx context.Context, id uuid.UUID, name *string) (*svcmodel.Assessment, error) {
	user := auth.MustHaveUser(ctx)

	_, err := a.inner.GetAssessment(ctx, id)
	if err != nil {
		return nil, err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(id.String()))
	if err != nil {
		return nil, fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	if !model.EditPermission.In(resource.Permissions) {
		return nil, NewErrForbidden("assessment", id.String())
	}

	return a.inner.UpdateAssessment(ctx, id, name)
}

func (a *AuthzAssessmentService) DeleteAssessment(ctx context.Context, id uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	// get assessment first to capture the 404 if any
	_, err := a.inner.GetAssessment(ctx, id)
	if err != nil {
		return err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(id.String()))
	if err != nil {
		return fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	if !model.DeletePermission.In(resource.Permissions) {
		return NewErrForbidden("assessment", id.String())
	}

	ctx, err = a.store.NewTransactionContext(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = store.Rollback(ctx)
	}()

	if err := a.inner.DeleteAssessment(ctx, id); err != nil {
		return err
	}

	if err := a.store.Authz().DeleteRelationships(ctx, store.NewRelationsQueryFilter().ByResourceIDs(model.AssessmentResource, id.String())); err != nil {
		return fmt.Errorf("authz: failed to delete relations: %w", err)
	}

	if _, err := store.Commit(ctx); err != nil {
		return err
	}

	return nil
}

func (a *AuthzAssessmentService) DeleteVCenterInventory(ctx context.Context, assessmentID uuid.UUID, vcenterID uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	// get assessment first to capture the 404 if any
	_, err := a.inner.GetAssessment(ctx, assessmentID)
	if err != nil {
		return err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(assessmentID.String()))
	if err != nil {
		return fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	if !model.DeletePermission.In(resource.Permissions) {
		return NewErrForbidden("assessment", assessmentID.String())
	}

	return a.inner.DeleteVCenterInventory(ctx, assessmentID, vcenterID)
}

func (a *AuthzAssessmentService) ShareAssessment(ctx context.Context, id uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	// get assessment first to capture the 404 if any
	_, err := a.inner.GetAssessment(ctx, id)
	if err != nil {
		return err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(id.String()))
	if err != nil {
		return fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	if !model.SharePermission.In(resource.Permissions) {
		return NewErrForbidden("assessment", id.String())
	}

	return a.inner.ShareAssessment(ctx, id)
}

func (a *AuthzAssessmentService) UnshareAssessment(ctx context.Context, id uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	// get assessment first to capture the 404 if any
	_, err := a.inner.GetAssessment(ctx, id)
	if err != nil {
		return err
	}

	resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(id.String()))
	if err != nil {
		return fmt.Errorf("authz: failed to get permissions: %w", err)
	}

	if !model.SharePermission.In(resource.Permissions) {
		return NewErrForbidden("assessment", id.String())
	}

	return a.inner.UnshareAssessment(ctx, id)
}

func (a *AuthzAssessmentService) AggregateInventories(ctx context.Context, assessmentID uuid.UUID, clusterIDs ...uuid.UUID) (svcmodel.AssessmentInventory, error) {
	// TODO: Add authz when this method will be exposed
	return a.inner.AggregateInventories(ctx, assessmentID, clusterIDs...)
}

func (a *AuthzAssessmentService) CreateTransaction(ctx context.Context, form mappers.TransactionCreateForm) (svcmodel.AssessmentTransaction, error) {
	user := auth.MustHaveUser(ctx)

	if user.Organization != form.OrgID || user.Username != form.Username {
		return svcmodel.AssessmentTransaction{}, NewErrForbidden("assessment", form.AssessmentID.String())
	}

	if form.Operation == svcmodel.AssessmentUpdate.String() {
		if _, err := a.GetAssessment(ctx, form.AssessmentID); err != nil {
			return svcmodel.AssessmentTransaction{}, err
		}

		resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(form.AssessmentID.String()))
		if err != nil {
			return svcmodel.AssessmentTransaction{}, fmt.Errorf("failed to get assessment permissions: %w", err)
		}

		if !model.EditPermission.In(resource.Permissions) {
			return svcmodel.AssessmentTransaction{}, NewErrForbidden("assessment", form.AssessmentID.String())
		}
	}

	return a.inner.CreateTransaction(ctx, form)
}

func (a *AuthzAssessmentService) GetTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) (svcmodel.AssessmentTransaction, error) {
	user := auth.MustHaveUser(ctx)

	transaction, err := a.inner.GetTransaction(ctx, assessmentID, transactionID)
	if err != nil {
		return svcmodel.AssessmentTransaction{}, err
	}

	if user.Organization != transaction.OrgID || user.Username != transaction.Username {
		return svcmodel.AssessmentTransaction{}, NewErrForbidden("transaction", transaction.ID.String())
	}

	return transaction, nil
}

func (a *AuthzAssessmentService) ListTransactions(ctx context.Context, filter *AssessmentTransactionFilter) ([]svcmodel.AssessmentTransaction, error) {
	user := auth.MustHaveUser(ctx)

	var scopedFilter AssessmentTransactionFilter
	if filter != nil {
		scopedFilter = *filter
	}

	scopedFilter.orgID = &user.Organization
	scopedFilter.username = &user.Username

	return a.inner.ListTransactions(ctx, &scopedFilter)
}

func (a *AuthzAssessmentService) UpsertTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID, inventory svcmodel.AssessmentInventory) error {
	user := auth.MustHaveUser(ctx)

	transaction, err := a.GetTransaction(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	if transaction.Operation == svcmodel.AssessmentUpdate {
		if _, err := a.inner.GetAssessment(ctx, transaction.AssessmentID); err != nil {
			return fmt.Errorf("failed to get assessment: %w", err)
		}

		resource, err := a.store.Authz().GetPermissions(ctx, user.Username, model.NewAssessmentResource(transaction.AssessmentID.String()))
		if err != nil {
			return fmt.Errorf("failed to get assessment permissions: %w", err)
		}

		if !model.EditPermission.In(resource.Permissions) {
			return NewErrForbidden("assessment", transaction.AssessmentID.String())
		}
	}

	return a.inner.UpsertTransaction(ctx, assessmentID, transactionID, inventory)
}

func (a *AuthzAssessmentService) RollbackTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	if _, err := a.GetTransaction(ctx, assessmentID, transactionID); err != nil {
		return err
	}
	return a.inner.RollbackTransaction(ctx, assessmentID, transactionID)
}

func (a *AuthzAssessmentService) CommitTransaction(ctx context.Context, assessmentID, transactionID uuid.UUID) error {
	user := auth.MustHaveUser(ctx)

	transaction, err := a.GetTransaction(ctx, assessmentID, transactionID)
	if err != nil {
		return err
	}

	txCtx, err := a.store.NewTransactionContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to create transaction: %w", err)
	}
	defer func() {
		_, _ = store.Rollback(txCtx)
	}()

	switch transaction.Operation {
	case svcmodel.AssessmentUpdate:
		if _, err := a.inner.GetAssessment(txCtx, transaction.AssessmentID); err != nil {
			return err
		}

		resource, err := a.store.Authz().GetPermissions(txCtx, user.Username, model.NewAssessmentResource(transaction.AssessmentID.String()))
		if err != nil {
			return fmt.Errorf("failed to get assessment permissions: %w", err)
		}

		if !model.EditPermission.In(resource.Permissions) {
			return NewErrForbidden("assessment", transaction.AssessmentID.String())
		}

	case svcmodel.AssessmentCreate:

		updates := store.NewRelationshipBuilder().
			With(model.NewAssessmentResource(assessmentID.String()), model.OwnerRelation, model.NewUserSubject(transaction.Username)).
			Build()

		if err := a.store.Authz().WriteRelationships(txCtx, updates); err != nil {
			return fmt.Errorf("authz: failed to write owner relation: %w", err)
		}

	default:
		return fmt.Errorf("unknown operation: %s", transaction.Operation)
	}

	if err := a.inner.CommitTransaction(txCtx, assessmentID, transactionID); err != nil {
		return err
	}

	if _, err := store.Commit(txCtx); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

func (a *AuthzAssessmentService) buildOwnerSharing(ctx context.Context, rels []model.Relationship) (*svcmodel.Sharing, error) {
	shared := make([]svcmodel.SharingSubject, 0, len(rels))
	for _, r := range rels {
		if r.Relation == model.OwnerRelation {
			continue
		}
		st := string(r.Subject.Kind)
		name := r.Subject.ID
		if r.Subject.Kind == model.OrgSubject {
			st = "group"
			groupID, err := uuid.Parse(r.Subject.ID)
			if err != nil {
				return nil, err
			}

			group, err := a.store.Accounts().GetGroup(ctx, groupID)
			if err != nil {
				return nil, err
			}

			name = group.Name
		}
		shared = append(shared, svcmodel.SharingSubject{Type: st, ID: r.Subject.ID, Name: name})
	}
	return &svcmodel.Sharing{
		IsShared:   len(shared) > 0,
		SharedWith: shared,
	}, nil
}

func (a *AuthzAssessmentService) buildViewerSharing(ownerName string, ownerUsername string) *svcmodel.Sharing {
	return &svcmodel.Sharing{
		IsShared:   true,
		SharedWith: []svcmodel.SharingSubject{},
		SharedBy:   &svcmodel.SharingSubject{Type: "username", ID: ownerUsername, Name: ownerName},
	}
}
