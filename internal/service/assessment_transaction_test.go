package service_test

import (
	"context"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-event-streamer/pkg/events"
	"github.com/kubev2v/migration-planner/internal/config"
	"github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/eventwrap"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	storemodel "github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/integrations/iam"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

const (
	DeleteStm                      = "DELETE FROM river_job WHERE queue = ?"
	DeleteAssessmentTransactionStm = "DELETE FROM assessment_transaction WHERE assessment_name = ?"
)

var _ = Describe("assessment transaction service", Ordered, func() {
	var (
		s              store.Store
		db             *gorm.DB
		eventSvc       service.AssessmentServicer
		svc            service.AssessmentServicer
		form           mappers.TransactionCreateForm
		assessmentForm mappers.AssessmentCreateForm
		ctx            context.Context
	)

	BeforeAll(func() {
		cfg, err := config.New()
		Expect(err).NotTo(HaveOccurred())
		db, err = store.InitDB(cfg)
		Expect(err).NotTo(HaveOccurred())
		s = store.NewStore(db)
		DeferCleanup(s.Close)

		accounts := service.NewAccountsService(s, service.NewIAMService(&iam.MockClient{}))
		eventSvc = eventwrap.NewEventAssessmentService(service.NewAssessmentService(s, nil, accounts), s, accounts)
		svc = service.NewAuthzAssessmentService(eventSvc, s, accounts)
	})

	BeforeEach(func() {
		testID := uuid.NewString()
		form = mappers.TransactionCreateForm{
			AssessmentID:   uuid.New(),
			AssessmentName: "rvtools-" + testID,
			OrgID:          "transaction-org-" + testID,
			Username:       "owner",
			OwnerFirstName: "Jane",
			OwnerLastName:  "Doe",
			Operation:      model.AssessmentCreate.String(),
		}
		ctx = ctxWithUser(form.Username, form.OrgID)
		assessmentForm = mappers.AssessmentCreateForm{
			ID:             form.AssessmentID,
			Name:           form.AssessmentName,
			OrgID:          form.OrgID,
			Username:       form.Username,
			OwnerFirstName: &form.OwnerFirstName,
			OwnerLastName:  &form.OwnerLastName,
			SourceType:     service.SourceTypeRvtools,
			MainInventory:  model.NewAssessmentInventory(uuid.New(), form.AssessmentID, form.AssessmentName, model.InventoryVersionV2, false, model.Inventory{}),
		}

		queue := "rvtools-test-" + testID

		assessmentID, assessmentName, orgID := form.AssessmentID, form.AssessmentName, form.OrgID
		DeferCleanup(func() {
			cleanupCtx := context.Background()
			Expect(db.Exec(DeleteStm, queue).Error).To(Succeed())
			Expect(db.Exec(DeleteAssessmentTransactionStm, assessmentName).Error).To(Succeed())
			Expect(s.Authz().DeleteRelationships(cleanupCtx, store.NewRelationsQueryFilter().
				ByResourceIDs(storemodel.AssessmentResource, assessmentID.String()))).To(Succeed())
			Expect(s.Assessment().Delete(cleanupCtx, assessmentID)).To(Succeed())
			Expect(db.Where(`payload #>> '{data,assessment,org_id}' = ? OR payload #>> '{data,user_action,data,org_id}' = ?`, orgID, orgID).
				Delete(&storemodel.OutboxEvent{}).Error).To(Succeed())
		})
	})

	Context("opening a transaction", func() {
		It("persists the requested assessment ID and owner names", func() {
			draft, err := svc.CreateTransaction(ctx, form)
			Expect(err).NotTo(HaveOccurred())

			Expect(draft.ID).NotTo(Equal(uuid.Nil))
			stored, err := svc.GetTransaction(ctx, form.AssessmentID, draft.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.OwnerFirstName).To(Equal(form.OwnerFirstName))
			Expect(stored.OwnerLastName).To(Equal(form.OwnerLastName))
		})

		DescribeTable("reuses a draft after PostgreSQL rejects a duplicate insert",
			func(operation model.AssessmentOperation) {
				form.Operation = operation.String()
				if operation == model.AssessmentUpdate {
					_, err := svc.CreateAssessment(ctx, assessmentForm)
					Expect(err).NotTo(HaveOccurred())
				}
				opened, err := svc.CreateTransaction(ctx, form)
				Expect(err).NotTo(HaveOccurred())
				retry := form
				if operation == model.AssessmentCreate {
					retry.AssessmentID = uuid.New()
				}

				reused, err := svc.CreateTransaction(ctx, retry)

				Expect(err).NotTo(HaveOccurred())
				Expect(reused.ID).To(Equal(opened.ID))
				Expect(reused.AssessmentID).To(Equal(opened.AssessmentID))
			},
			Entry("create uses the scoped assessment name", model.AssessmentCreate),
			Entry("update uses the assessment ID", model.AssessmentUpdate),
		)

		It("returns a name conflict when the assessment is already published", func() {
			_, err := svc.CreateAssessment(ctx, assessmentForm)
			Expect(err).NotTo(HaveOccurred())

			_, err = svc.CreateTransaction(ctx, form)

			Expect(err).To(BeAssignableToTypeOf(&service.ErrDuplicateKey{}))
		})
	})

	Context("authorization", func() {
		It("returns not found when the transaction belongs to another assessment", func() {
			draft, err := svc.CreateTransaction(ctx, form)
			Expect(err).NotTo(HaveOccurred())

			_, err = svc.GetTransaction(ctx, uuid.New(), draft.ID)

			Expect(err).To(BeAssignableToTypeOf(&service.ErrResourceNotFound{}))
		})

		DescribeTable("get rejects access to another caller's draft",
			func(username, orgID string) {
				draft, err := svc.CreateTransaction(ctx, form)
				Expect(err).NotTo(HaveOccurred())
				if username == "" {
					username = form.Username
				}
				if orgID == "" {
					orgID = form.OrgID
				}

				_, err = svc.GetTransaction(ctxWithUser(username, orgID), draft.AssessmentID, draft.ID)

				Expect(err).To(BeAssignableToTypeOf(&service.ErrForbidden{}))
			},
			Entry("different username", "other", ""),
			Entry("different org", "", "other"),
		)

		It("lists only the caller's drafts, even when other drafts match the assessment filters", func() {
			draft, err := svc.CreateTransaction(ctx, form)
			Expect(err).NotTo(HaveOccurred())
			otherUser, otherOrg := form, form
			otherUser.AssessmentID, otherUser.Username = uuid.New(), "other"
			otherOrg.AssessmentID, otherOrg.OrgID = uuid.New(), "other"
			_, err = s.Transaction().Create(ctx, otherUser.ToModel())
			Expect(err).NotTo(HaveOccurred())
			_, err = s.Transaction().Create(ctx, otherOrg.ToModel())
			Expect(err).NotTo(HaveOccurred())
			filter := service.NewAssessmentTransactionFilter().ByAssessmentName(form.AssessmentName)

			drafts, err := svc.ListTransactions(ctx, filter)

			Expect(err).NotTo(HaveOccurred())
			Expect(drafts).To(HaveLen(1))
			Expect(drafts[0].ID).To(Equal(draft.ID))
		})

		It("rejects viewer to open a transaction for shared assessment", func() {
			assessmentForm.Username = "assessment-owner"
			_, err := svc.CreateAssessment(ctxWithUser(assessmentForm.Username, form.OrgID), assessmentForm)
			Expect(err).NotTo(HaveOccurred())
			updates := store.NewRelationshipBuilder().
				With(storemodel.NewAssessmentResource(form.AssessmentID.String()), storemodel.ViewerRelation, storemodel.NewUserSubject(form.Username)).
				Build()
			Expect(s.Authz().WriteRelationships(ctx, updates)).To(Succeed())

			form.Operation = model.AssessmentUpdate.String()
			_, err = svc.CreateTransaction(ctx, form)
			Expect(err).To(BeAssignableToTypeOf(&service.ErrForbidden{}))
		})

		It("rechecks edit permission when committing an update", func() {
			_, err := svc.CreateAssessment(ctx, assessmentForm)
			Expect(err).NotTo(HaveOccurred())
			form.Operation = model.AssessmentUpdate.String()
			draft, err := svc.CreateTransaction(ctx, form)
			Expect(err).NotTo(HaveOccurred())
			Expect(s.Transaction().UpsertInventories(ctx, draft.ID,
				model.NewAssessmentInventory(uuid.New(), draft.AssessmentID, "vc-1", model.InventoryVersionV2, true, model.Inventory{
					VcenterId: "vc-1",
					Vcenter: &model.InventoryData{
						Vcenter: &model.VCenter{Id: "vc-1"},
						Vms:     model.VMs{Total: 3},
					},
				}),
			)).To(Succeed())
			Expect(s.Authz().DeleteRelationships(ctx, store.NewRelationsQueryFilter().
				ByResourceIDs(storemodel.AssessmentResource, form.AssessmentID.String()))).To(Succeed())
			viewerUpdates := store.NewRelationshipBuilder().
				With(storemodel.NewAssessmentResource(form.AssessmentID.String()), storemodel.ViewerRelation, storemodel.NewUserSubject(form.Username)).
				Build()
			Expect(s.Authz().WriteRelationships(ctx, viewerUpdates)).To(Succeed())

			err = svc.CommitTransaction(ctx, draft.AssessmentID, draft.ID)

			Expect(err).To(BeAssignableToTypeOf(&service.ErrForbidden{}))
			_, err = svc.GetTransaction(ctx, draft.AssessmentID, draft.ID)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Context("committing a draft", func() {
		DescribeTable("publishes an assessment-created event through the assessment service", func(authEnabled bool) {
			txCtx, err := s.NewTransactionContext(ctx)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_, err := store.Rollback(txCtx)
				Expect(err).NotTo(HaveOccurred())
			})

			assessmentSvc := eventSvc
			if authEnabled {
				assessmentSvc = svc
			}

			draft, err := assessmentSvc.CreateTransaction(txCtx, form)
			Expect(err).NotTo(HaveOccurred())
			inventory := model.NewAssessmentInventory(uuid.New(), draft.AssessmentID, "vc-1", model.InventoryVersionV2, true, model.Inventory{
				VcenterId: "vc-1",
				Vcenter:   &model.InventoryData{Vcenter: &model.VCenter{Id: "vc-1"}},
			})
			Expect(assessmentSvc.UpsertTransaction(txCtx, draft.AssessmentID, draft.ID, inventory)).To(Succeed())
			Expect(assessmentSvc.CommitTransaction(txCtx, draft.AssessmentID, draft.ID)).To(Succeed())

			_, err = assessmentSvc.GetAssessment(txCtx, draft.AssessmentID)
			Expect(err).NotTo(HaveOccurred())
			outbox, err := s.Outbox().List(txCtx)
			Expect(err).NotTo(HaveOccurred())
			Expect(outbox).To(ContainElement(WithTransform(func(event storemodel.OutboxEvent) string {
				return string(event.Payload)
			}, And(ContainSubstring(events.AssessmentCreatedEventType), ContainSubstring(draft.AssessmentID.String())))))
		},
			Entry("with authorization", true),
			Entry("without authorization", false),
		)

		It("publishes the owner names and aggregated inventories and deletes the create draft", func() {
			draft, err := svc.CreateTransaction(ctx, form)
			Expect(err).NotTo(HaveOccurred())
			Expect(s.Transaction().UpsertInventories(ctx, draft.ID,
				model.NewAssessmentInventory(uuid.New(), draft.AssessmentID, "vc-1", model.InventoryVersionV2, true, model.Inventory{
					VcenterId: "vc-1",
					Vcenter: &model.InventoryData{
						Vcenter: &model.VCenter{Id: "vc-1"},
						Vms:     model.VMs{Total: 3},
					},
				}),
				model.NewAssessmentInventory(uuid.New(), draft.AssessmentID, "vc-2", model.InventoryVersionV2, true, model.Inventory{
					VcenterId: "vc-2",
					Vcenter: &model.InventoryData{
						Vcenter: &model.VCenter{Id: "vc-2"},
						Vms:     model.VMs{Total: 5},
					},
				}),
			)).To(Succeed())

			Expect(svc.CommitTransaction(ctx, draft.AssessmentID, draft.ID)).To(Succeed())

			published, err := svc.GetAssessment(ctx, draft.AssessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(published.OwnerFirstName).To(HaveValue(Equal(form.OwnerFirstName)))
			Expect(published.OwnerLastName).To(HaveValue(Equal(form.OwnerLastName)))
			Expect(published.MainInventory.VMsCount).To(Equal(8))
			Expect(published.SubsetInventories).To(HaveLen(2))
			_, err = s.Transaction().Get(ctx, draft.ID)
			Expect(err).To(MatchError(store.ErrRecordNotFound))
		})

		It("adds and replaces vCenters while retaining the others and rebuilding the main inventory", func() {
			old := model.NewAssessmentInventory(uuid.New(), form.AssessmentID, "vc-1", model.InventoryVersionV2, true, model.Inventory{
				VcenterId: "vc-1",
				Vcenter: &model.InventoryData{
					Vcenter: &model.VCenter{Id: "vc-1"},
					Vms:     model.VMs{Total: 4},
				},
			})
			untouched := model.NewAssessmentInventory(uuid.New(), form.AssessmentID, "vc-2", model.InventoryVersionV2, true, model.Inventory{
				VcenterId: "vc-2",
				Vcenter: &model.InventoryData{
					Vcenter: &model.VCenter{Id: "vc-2"},
					Vms:     model.VMs{Total: 7},
				},
			})
			main := model.NewAssessmentInventory(uuid.New(), form.AssessmentID, "main", model.InventoryVersionV2, false, model.Inventory{
				VcenterId: "main",
				Vcenter: &model.InventoryData{
					Vcenter: &model.VCenter{Id: "main"},
					Vms:     model.VMs{Total: 11},
				},
			})
			assessmentForm.MainInventory = main
			assessmentForm.SubsetInventories = []model.AssessmentInventory{old, untouched}
			_, err := svc.CreateAssessment(ctx, assessmentForm)
			Expect(err).NotTo(HaveOccurred())

			form.Operation = model.AssessmentUpdate.String()
			draft, err := svc.CreateTransaction(ctx, form)
			Expect(err).NotTo(HaveOccurred())
			Expect(s.Transaction().UpsertInventories(ctx, draft.ID,
				model.NewAssessmentInventory(uuid.New(), draft.AssessmentID, "vc-1", model.InventoryVersionV2, true, model.Inventory{
					VcenterId: "vc-1",
					Vcenter: &model.InventoryData{
						Vcenter: &model.VCenter{Id: "vc-1"},
						Vms:     model.VMs{Total: 6},
					},
				}),
				model.NewAssessmentInventory(uuid.New(), draft.AssessmentID, "vc-3", model.InventoryVersionV2, true, model.Inventory{
					VcenterId: "vc-3",
					Vcenter: &model.InventoryData{
						Vcenter: &model.VCenter{Id: "vc-3"},
						Vms:     model.VMs{Total: 2},
					},
				}),
			)).To(Succeed())

			Expect(svc.CommitTransaction(ctx, draft.AssessmentID, draft.ID)).To(Succeed())

			published, err := s.Assessment().Get(ctx, draft.AssessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(published.MainInventory.ID).To(Equal(main.ID))
			Expect(published.MainInventory.VMsCount).To(Equal(15))
			Expect(published.SubsetInventories).To(HaveLen(3))
			inventories := make(map[string]model.AssessmentInventory)
			for _, inventory := range published.SubsetInventories {
				inventories[inventory.VCenterID] = inventory
			}
			Expect(inventories["vc-1"].ID).To(Equal(old.ID))
			Expect(inventories["vc-1"].VMsCount).To(Equal(6))
			Expect(inventories["vc-2"].ID).To(Equal(untouched.ID))
			Expect(inventories["vc-2"].VMsCount).To(Equal(7))
			Expect(inventories["vc-3"].VMsCount).To(Equal(2))
			_, err = s.Transaction().Get(ctx, draft.ID)
			Expect(err).To(MatchError(store.ErrRecordNotFound))
		})
	})

})
