package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kubev2v/migration-planner/pkg/integrations/notification"

	"github.com/google/uuid"
	svcmodel "github.com/kubev2v/migration-planner/internal/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"

	v1alpha1 "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/config"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/eventwrap"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/integrations/iam"
)

const (
	insertSourceStm              = "INSERT INTO sources (id, name, username, org_id, inventory) VALUES ('%s', '%s', '%s', '%s', '%s');"
	insertAssessmentStm          = "INSERT INTO assessments (id, created_at, name, org_id, username, owner_first_name, owner_last_name, source_type, source_id) VALUES ('%s', now(), '%s', '%s', '%s', '%s', '%s', '%s', %s);"
	insertAssessmentInventoryStm = "INSERT INTO assessment_inventories (id, assessment_id, name, vcenter_id, is_subset, vms_count, hosts_count, networks_count, datastores_count, version, inventory) VALUES (gen_random_uuid()::text, '%s', '%s', '%s', %t, 0, 0, 0, 0, 2, '%s');"
	countOutboxByTypeStm         = "SELECT COUNT(*) FROM outbox_events WHERE event_type = ?;"
	countOutboxEventsStm         = "SELECT COUNT(*) FROM outbox_events;"
)

type failingInventoryUpsert struct{ store.Assessment }

func (f failingInventoryUpsert) UpsertInventories(context.Context, ...svcmodel.AssessmentInventory) error {
	return errors.New("forced inventory upsert failure")
}

type storeWithAssessmentOverride struct {
	store.Store
	assessment store.Assessment
}

func (s storeWithAssessmentOverride) Assessment() store.Assessment {
	return s.assessment
}

// createViaTx builds an assessment through the transaction flow (open -> stage -> commit)
func createViaTx(ctx context.Context, svc service.AssessmentServicer, s store.Store, form mappers.AssessmentCreateForm) (*svcmodel.Assessment, error) {
	txForm := mappers.TransactionCreateForm{
		AssessmentID:   form.ID,
		AssessmentName: form.Name,
		OrgID:          form.OrgID,
		Username:       form.Username,
		Operation:      svcmodel.AssessmentCreate.String(),
		SourceType:     form.SourceType,
		SourceID:       form.SourceID,
	}
	if form.OwnerFirstName != nil {
		txForm.OwnerFirstName = *form.OwnerFirstName
	}
	if form.OwnerLastName != nil {
		txForm.OwnerLastName = *form.OwnerLastName
	}
	// Inventory assessments stage the inline inventory through BeginTransaction
	// (agent reads from the source store); rvtools subsets are staged below.
	if form.SourceType == service.SourceTypeInventory {
		txForm.Inventory = &form.MainInventory
	}

	tx, err := svc.BeginTransaction(ctx, txForm)
	if err != nil {
		return nil, err
	}

	if form.SourceType == service.SourceTypeRvtools && len(form.SubsetInventories) > 0 {
		if err := s.Transaction().UpsertInventories(ctx, tx.ID, form.SubsetInventories...); err != nil {
			return nil, err
		}
	}

	if err := svc.CommitTransaction(ctx, tx.AssessmentID, tx.ID); err != nil {
		return nil, err
	}
	return svc.GetAssessment(ctx, tx.AssessmentID)
}

var _ = Describe("assessment service", Ordered, func() {
	var (
		s             store.Store
		gormdb        *gorm.DB
		svc           service.AssessmentServicer
		assessmentIDs []uuid.UUID
	)

	BeforeAll(func() {
		cfg, err := config.New()
		Expect(err).To(BeNil())
		db, err := store.InitDB(cfg)
		Expect(err).To(BeNil())

		s = store.NewStore(db)
		gormdb = db
		mockIAMClient := &iam.MockClient{}
		iamService := service.NewIAMService(mockIAMClient)
		accountsSvc := service.NewAccountsService(s, iamService)
		inner := service.NewAssessmentService(s, nil, accountsSvc)
		svc = eventwrap.NewEventAssessmentService(inner, s, accountsSvc)
	})

	AfterAll(func() {
		_ = s.Close()
	})

	Context("inventory lookup", func() {
		var assessmentID, vcenterID uuid.UUID
		BeforeEach(func() {
			assessmentID, vcenterID = uuid.New(), uuid.New()
			Expect(gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Inventory lookup", "org1", "user1", "John", "Doe", service.SourceTypeRvtools, "NULL")).Error).To(Succeed())
			Expect(gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID, "main", vcenterID, false, `{"clusters":{"cluster-1":{"vms":{"total":10}}}}`)).Error).To(Succeed())
			Expect(gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID, "subset", vcenterID, true, `{"clusters":{"cluster-1":{"vms":{"total":10}}}}`)).Error).To(Succeed())
		})
		AfterEach(func() {
			Expect(s.Assessment().Delete(context.Background(), assessmentID)).To(Succeed())
		})

		It("returns the matching RVTools subset inventory", func() {
			inventory, err := svc.GetVcenterInventory(context.Background(), assessmentID, vcenterID)
			Expect(err).NotTo(HaveOccurred())
			Expect(inventory.Name).To(Equal("subset"))
			Expect(inventory.VCenterID).To(Equal(vcenterID.String()))
		})

		It("returns the requested cluster inventory", func() {
			cluster, err := svc.GetClusterInventory(context.Background(), assessmentID, vcenterID, "cluster-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(cluster.Vms.Total).To(Equal(10))
		})
	})

	Context("ListAssessments", func() {
		BeforeEach(func() {
			// Create test data
			assessmentIDs = []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentIDs[0], "Test Assessment 1", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentIDs[1], "Another Test", "org1", "user1", "John", "Doe", service.SourceTypeRvtools, "NULL"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentIDs[2], "Production Assessment", "org2", "user12", "Jane", "Smith", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
		})

		It("emits visitor identity from the request context after ID filtering", func() {
			filter := service.NewAssessmentFilter().WithIDs(assessmentIDs[:2])
			ctx := auth.NewTokenContext(context.TODO(), auth.User{
				Username:     "visitor-user",
				Organization: "visitor-org",
			})
			assessments, err := svc.ListAssessments(ctx, filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(2))
			for _, assessment := range assessments {
				Expect(assessment.Username).To(Equal("user1"))
			}

			var count int64
			gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeKafka).Scan(&count)
			Expect(count).To(Equal(int64(1)))

			var outboxEvent model.OutboxEvent
			tx := gormdb.Raw(
				"SELECT * FROM outbox_events WHERE event_type = ? ORDER BY id DESC LIMIT 1",
				eventwrap.EventTypeKafka,
			).Scan(&outboxEvent)
			Expect(tx.Error).To(BeNil())

			var event struct {
				Data struct {
					UserAction struct {
						Username string `json:"username"`
						Data     struct {
							OrgID string `json:"org_id"`
						} `json:"data"`
					} `json:"user_action"`
				} `json:"data"`
			}
			Expect(json.Unmarshal(outboxEvent.Payload, &event)).To(Succeed())
			Expect(event.Data.UserAction.Username).To(Equal("visitor-user"))
			Expect(event.Data.UserAction.Data.OrgID).To(Equal("visitor-org"))
		})

		It("filters assessments by source", func() {
			filter := service.NewAssessmentFilter().
				WithIDs(assessmentIDs[:2]).
				WithSource(service.SourceTypeInventory)
			assessments, err := svc.ListAssessments(auth.NewTokenContext(context.TODO(), auth.User{
				Username: "user1", Organization: "org1",
			}), filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(1))
			Expect(assessments[0].SourceType).To(Equal(service.SourceTypeInventory))
		})

		It("filters assessments by name pattern", func() {
			filter := service.NewAssessmentFilter().WithNameLike("Test")
			assessments, err := svc.ListAssessments(auth.NewTokenContext(context.TODO(), auth.User{
				Username: "user1", Organization: "org1",
			}), filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(2))
			for _, assessment := range assessments {
				Expect(assessment.Name).To(ContainSubstring("Test"))
			}
		})

		It("filters assessments by source ID", func() {
			// Create a source first
			sourceID := uuid.New()
			// Use NULL::jsonb for NULL inventory value
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO sources (id, name, username, org_id, inventory) VALUES ('%s', '%s', '%s', '%s', NULL);", sourceID.String(), "test-source", "user1", "org1"))
			Expect(tx.Error).To(BeNil())

			// Create assessments - one with the sourceID, one without
			assessment1ID := uuid.New()
			assessment2ID := uuid.New()
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessment1ID.String(), "Assessment with Source", "org1", "user1", "John", "Doe", service.SourceTypeAgent, fmt.Sprintf("'%s'", sourceID.String())))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessment2ID.String(), "Assessment without Source", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			filter := service.NewAssessmentFilter().WithSourceID(sourceID.String())
			assessments, err := svc.ListAssessments(auth.NewTokenContext(context.TODO(), auth.User{
				Username: "user1", Organization: "org1",
			}), filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(1))
			Expect(assessments[0].ID).To(Equal(assessment1ID))
			Expect(assessments[0].SourceID).ToNot(BeNil())
			Expect(*assessments[0].SourceID).To(Equal(sourceID))
		})

		It("returns empty list when filtering by non-existent source ID", func() {
			// Create assessments without sourceID
			assessment1ID := uuid.New()
			assessment2ID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessment1ID.String(), "Assessment 1", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessment2ID.String(), "Assessment 2", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			// Use a non-existent sourceID
			nonExistentSourceID := uuid.New()
			filter := service.NewAssessmentFilter().WithSourceID(nonExistentSourceID.String())
			assessments, err := svc.ListAssessments(auth.NewTokenContext(context.TODO(), auth.User{
				Username: "user1", Organization: "org1",
			}), filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(0))
		})

		AfterEach(func() {
			assessmentIDs = nil
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
			gormdb.Exec("DELETE FROM sources;")
		})
	})

	Context("GetAssessment", func() {
		It("successfully gets an assessment", func() {
			assessmentID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Test Assessment", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			assessment, err := svc.GetAssessment(context.TODO(), assessmentID)

			Expect(err).To(BeNil())
			Expect(assessment).ToNot(BeNil())
			Expect(assessment.ID).To(Equal(assessmentID))
			Expect(assessment.Name).To(Equal("Test Assessment"))
		})

		It("returns error for non-existent assessment", func() {
			nonExistentID := uuid.New()

			assessment, err := svc.GetAssessment(context.TODO(), nonExistentID)

			Expect(err).ToNot(BeNil())
			Expect(assessment).To(BeNil())
			Expect(err.Error()).To(ContainSubstring(fmt.Sprintf("assessment %s not found", nonExistentID)))
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
			gormdb.Exec("DELETE FROM sources;")
		})
	})

	Context("CreateAssessment", func() {
		Context("with inventory source", func() {
			It("successfully creates assessment with inventory", func() {
				inventoryJSON, _ := json.Marshal(v1alpha1.Inventory{
					VcenterId: "test-vcenter",
					Vcenter: &v1alpha1.InventoryData{
						Vms:   v1alpha1.VMs{Total: 10},
						Infra: v1alpha1.Infra{TotalHosts: 5},
					},
				})

				testAssessmentID := uuid.New()
				ownerFirstName := "Alice"
				ownerLastName := "Johnson"
				inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), testAssessmentID, "Test Assessment", false, inventoryJSON)
				Expect(err).To(BeNil())
				createForm := mappers.AssessmentCreateForm{
					ID:             testAssessmentID,
					Name:           "Test Assessment",
					OrgID:          "org1",
					Username:       "user1",
					OwnerFirstName: &ownerFirstName,
					OwnerLastName:  &ownerLastName,
					SourceType:     service.SourceTypeInventory,
					MainInventory:  inv,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).To(BeNil())
				Expect(assessment).ToNot(BeNil())
				Expect(assessment.ID).To(Equal(testAssessmentID))
				Expect(assessment.Name).To(Equal("Test Assessment"))
				Expect(assessment.Username).To(Equal("user1"))
				Expect(assessment.SourceType).To(Equal(service.SourceTypeInventory))
				Expect(assessment.SourceID).To(BeNil())
				Expect(assessment.MainInventory.ID).NotTo(Equal(uuid.Nil))
				Expect(assessment.MainInventory.Inventory.Vcenter.Vms.Total).To(Equal(10))
				Expect(assessment.SubsetInventories).To(BeEmpty())
				// Verify owner fields are properly mapped from user context
				Expect(assessment.OwnerFirstName).ToNot(BeNil())
				Expect(*assessment.OwnerFirstName).To(Equal("Alice"))
				Expect(assessment.OwnerLastName).ToNot(BeNil())
				Expect(*assessment.OwnerLastName).To(Equal("Johnson"))

				var count int64
				gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeKafka).Scan(&count)
				Expect(count).To(Equal(int64(1)))
			})

			It("successfully creates assessment without owner fields (nil values)", func() {
				inventoryJSON, _ := json.Marshal(v1alpha1.Inventory{
					VcenterId: "test-vcenter",
					Vcenter: &v1alpha1.InventoryData{
						Vms:   v1alpha1.VMs{Total: 10},
						Infra: v1alpha1.Infra{TotalHosts: 5},
					},
				})

				testAssessmentID := uuid.New()
				inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), testAssessmentID, "Test Assessment No Owner", false, inventoryJSON)
				Expect(err).To(BeNil())
				createForm := mappers.AssessmentCreateForm{
					ID:             testAssessmentID,
					Name:           "Test Assessment No Owner",
					OrgID:          "org1",
					Username:       "user1",
					OwnerFirstName: nil, // Test nil values
					OwnerLastName:  nil,
					SourceType:     service.SourceTypeInventory,
					MainInventory:  inv,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).To(BeNil())
				Expect(assessment).ToNot(BeNil())
				Expect(assessment.ID).To(Equal(testAssessmentID))
				Expect(assessment.Name).To(Equal("Test Assessment No Owner"))
				// Verify owner fields are nil when not provided
				Expect(assessment.OwnerFirstName).To(BeNil())
				Expect(assessment.OwnerLastName).To(BeNil())
			})

			It("fails to create assessment when name already exists (duplicate key constraint)", func() {
				inventoryJSON, _ := json.Marshal(v1alpha1.Inventory{
					VcenterId: "test-vcenter",
					Vcenter: &v1alpha1.InventoryData{
						Vms:   v1alpha1.VMs{Total: 10},
						Infra: v1alpha1.Infra{TotalHosts: 5},
					},
				})

				name := "Duplicate Assessment"
				// Insert first assessment directly via DB
				assessmentID := uuid.New()
				tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), name, "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
				Expect(tx.Error).To(BeNil())

				// Second creation with same name should fail via service (unique constraint)
				inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), uuid.New(), name, false, inventoryJSON)
				Expect(err).To(BeNil())
				secondForm := mappers.AssessmentCreateForm{
					ID:            uuid.New(),
					Name:          name, // duplicate name
					OrgID:         "org1",
					Username:      "user1",
					SourceType:    service.SourceTypeInventory,
					MainInventory: inv,
				}

				secondAssessment, secondErr := createViaTx(context.TODO(), svc, s, secondForm)
				Expect(secondErr).ToNot(BeNil())
				Expect(secondAssessment).To(BeNil())
				var dupErr *service.ErrDuplicateKey
				Expect(errors.As(secondErr, &dupErr)).To(BeTrue(), "expected ErrDuplicateKey error type")

				var count int64
				gormdb.Raw(countOutboxEventsStm).Scan(&count)
				Expect(count).To(Equal(int64(0)))
			})
		})

		Context("with source (sourceID)", func() {
			It("successfully creates assessment with valid source", func() {
				// Create a source with inventory first
				sourceID := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org1", inventoryJSON))
				Expect(tx.Error).To(BeNil())

				testAssessmentID := uuid.New()
				createForm := mappers.AssessmentCreateForm{
					ID:         testAssessmentID,
					Name:       "Test Assessment",
					OrgID:      "org1",
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &sourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).To(BeNil())
				Expect(assessment).ToNot(BeNil())
				Expect(assessment.ID).To(Equal(testAssessmentID))
				Expect(assessment.Username).To(Equal("user1"))
				Expect(assessment.SourceType).To(Equal(service.SourceTypeAgent))
				Expect(assessment.SourceID).ToNot(BeNil())
				Expect(assessment.SourceID.String()).To(Equal(sourceID.String()))
				Expect(assessment.MainInventory.ID).NotTo(Equal(uuid.Nil))
				Expect(assessment.MainInventory.Inventory.Vcenter.Vms.Total).To(Equal(10))
				Expect(assessment.SubsetInventories).To(BeEmpty())
			})

			It("fails when user orgID is different than source orgID", func() {
				// Create a source in different org
				sourceID := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org2", inventoryJSON))
				Expect(tx.Error).To(BeNil())

				createForm := mappers.AssessmentCreateForm{
					ID:         uuid.New(),
					Name:       "Test Assessment",
					OrgID:      "org1", // Different org than source
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &sourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).ToNot(BeNil())
				Expect(assessment).To(BeNil())
				Expect(err.Error()).To(ContainSubstring("forbidden to create assessment from source id"))
			})

			It("fails when source has no inventory", func() {
				// Create a source without inventory
				sourceID := uuid.New()

				tx := gormdb.Exec(fmt.Sprintf("INSERT INTO sources (id, name, username, org_id, inventory) VALUES ('%s', '%s', '%s', '%s', %s);", sourceID, "test-source", "user1", "org1", "NULL"))
				Expect(tx.Error).To(BeNil())

				createForm := mappers.AssessmentCreateForm{
					ID:         uuid.New(),
					Name:       "Test Assessment",
					OrgID:      "org1",
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &sourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).ToNot(BeNil())
				Expect(assessment).To(BeNil())
				Expect(err.Error()).To(ContainSubstring("source has no inventory"))
			})

			It("fails when source does not exist", func() {
				nonExistentSourceID := uuid.New()

				createForm := mappers.AssessmentCreateForm{
					ID:         uuid.New(),
					Name:       "Test Assessment",
					OrgID:      "org1",
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &nonExistentSourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).ToNot(BeNil())
				Expect(assessment).To(BeNil())
				Expect(err.Error()).To(ContainSubstring("record not found"))
			})

			It("successfully creates assessment from source with V1 inventory and stores correct version", func() {
				sourceID := uuid.New()
				v1InventoryJSON := `{"vms":{"total":100,"totalMigratable":80},"infra":{"totalHosts":10,"totalClusters":2},"vcenter":{"id":"vcenter-123","name":"test-vcenter"}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org1", v1InventoryJSON))
				Expect(tx.Error).To(BeNil())

				testAssessmentID := uuid.New()
				createForm := mappers.AssessmentCreateForm{
					ID:         testAssessmentID,
					Name:       "V1 Assessment",
					OrgID:      "org1",
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &sourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).To(BeNil())
				Expect(assessment).ToNot(BeNil())
				Expect(assessment.ID).To(Equal(testAssessmentID))
				Expect(assessment.MainInventory.ID).NotTo(Equal(uuid.Nil))
				Expect(assessment.MainInventory.Inventory.Vcenter.Vms.Total).To(Equal(100))
				Expect(assessment.SubsetInventories).To(BeEmpty())

				var inventoryVersion int
				tx = gormdb.Raw("SELECT version FROM assessment_inventories WHERE assessment_id = ?", testAssessmentID).Scan(&inventoryVersion)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryVersion).To(Equal(1))
			})

			It("successfully creates assessment from source and stores V2 version", func() {
				sourceID := uuid.New()
				v2InventoryJSON := `{"vcenter_id":"vcenter-456","vcenter":{"vms":{"total":200,"totalMigratable":150},"infra":{"totalHosts":20,"totalClusters":5}},"clusters":{}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org1", v2InventoryJSON))
				Expect(tx.Error).To(BeNil())

				testAssessmentID := uuid.New()
				createForm := mappers.AssessmentCreateForm{
					ID:         testAssessmentID,
					Name:       "V2 Assessment",
					OrgID:      "org1",
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &sourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				Expect(err).To(BeNil())
				Expect(assessment).ToNot(BeNil())
				Expect(assessment.ID).To(Equal(testAssessmentID))
				Expect(assessment.MainInventory.ID).NotTo(Equal(uuid.Nil))
				Expect(assessment.MainInventory.Inventory.Vcenter.Vms.Total).To(Equal(200))
				Expect(assessment.SubsetInventories).To(BeEmpty())

				var inventoryVersion int
				tx = gormdb.Raw("SELECT version FROM assessment_inventories WHERE assessment_id = ?", testAssessmentID).Scan(&inventoryVersion)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryVersion).To(Equal(2))
			})
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
			gormdb.Exec("DELETE FROM sources;")
		})
	})

	Context("UpdateAssessment", func() {
		DescribeTable("returns ErrDuplicateKey when the new name already exists", func(withSource bool) {
			sourceID := "NULL"
			sourceType := service.SourceTypeInventory
			if withSource {
				id := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":10}}}`
				Expect(gormdb.Exec(fmt.Sprintf(insertSourceStm, id, "test-source", "user1", "org1", inventoryJSON)).Error).To(Succeed())
				sourceID = fmt.Sprintf("'%s'", id)
				sourceType = service.SourceTypeAgent
			}

			assessmentID := uuid.New()
			newName := "Existing Assessment"
			Expect(gormdb.Exec(fmt.Sprintf(insertAssessmentStm, uuid.New(), newName, "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL")).Error).To(Succeed())
			Expect(gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Original Name", "org1", "user1", "John", "Doe", sourceType, sourceID)).Error).To(Succeed())

			updatedAssessment, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName)

			Expect(updatedAssessment).To(BeNil())
			var duplicateErr *service.ErrDuplicateKey
			Expect(errors.As(err, &duplicateErr)).To(BeTrue(), "expected ErrDuplicateKey, got %v", err)
		},
			Entry("without a source", false),
			Entry("with a source", true),
		)

		Context("assessment with sourceID (source type)", func() {
			It("successfully updates assessment name and adds new inventory", func() {
				// Create a source with inventory
				sourceID := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":15},"infra":{"totalHosts":7}}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org1", inventoryJSON))
				Expect(tx.Error).To(BeNil())

				// Create assessment with sourceID
				assessmentID := uuid.New()
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Original Name", "org1", "user1", "John", "Doe", service.SourceTypeAgent, fmt.Sprintf("'%s'", sourceID)))
				Expect(tx.Error).To(BeNil())

				// Add initial inventory
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID.String(), "test", "", false, `{"vcenter_id":"old-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`))
				Expect(tx.Error).To(BeNil())

				newName := "Updated Name"
				updatedAssessment, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName)

				Expect(err).To(BeNil())
				Expect(updatedAssessment).ToNot(BeNil())
				Expect(updatedAssessment.Name).To(Equal("Updated Name"))
				Expect(updatedAssessment.UpdatedAt).ToNot(BeNil())

				// Verify that a new inventory was created from the source
				var inventoryCount int
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(2))
			})

			It("refreshes source inventory when a new name is provided", func() {
				// Create a source with inventory
				sourceID := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":15},"infra":{"totalHosts":7}}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org1", inventoryJSON))
				Expect(tx.Error).To(BeNil())

				// Create assessment with sourceID
				assessmentID := uuid.New()
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Original Name", "org1", "user1", "John", "Doe", service.SourceTypeAgent, fmt.Sprintf("'%s'", sourceID)))
				Expect(tx.Error).To(BeNil())

				// Add initial inventory
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID.String(), "test", "", false, `{"vcenter_id":"old-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`))
				Expect(tx.Error).To(BeNil())

				newName := "Updated Name"
				updatedAssessment, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName)

				Expect(err).To(BeNil())
				Expect(updatedAssessment.Name).To(Equal("Updated Name"))

				// Should create new inventory entry since source has inventory
				var inventoryCount int
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(2))
			})

			It("creates a new inventory on every PUT operation for sourceID-based assessments", func() {
				// Create a source with inventory
				sourceID := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":15},"infra":{"totalHosts":7}}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org1", inventoryJSON))
				Expect(tx.Error).To(BeNil())

				// Create assessment with sourceID
				assessmentID := uuid.New()
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Original Name", "org1", "user1", "John", "Doe", service.SourceTypeAgent, fmt.Sprintf("'%s'", sourceID)))
				Expect(tx.Error).To(BeNil())

				// Add initial inventory
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID.String(), "test", "", false, `{"vcenter_id":"old-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`))
				Expect(tx.Error).To(BeNil())

				// Verify initial state: 0 inventories
				var inventoryCount int
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(1))

				// First update
				newName1 := "Updated Name 1"
				_, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName1)
				Expect(err).To(BeNil())

				// Should have 1 inventory now
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(2))

				// Second update
				newName2 := "Updated Name 2"
				_, err = svc.UpdateAssessment(context.TODO(), assessmentID, &newName2)
				Expect(err).To(BeNil())

				// Should have 2 inventories now
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(3))

				// Third update
				newName3 := "Updated Name 3"
				_, err = svc.UpdateAssessment(context.TODO(), assessmentID, &newName3)
				Expect(err).To(BeNil())

				// Should have 3 inventories now
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(4))
			})

			It("successfully updates when source is deleted (source_id becomes NULL)", func() {
				// Create a source first
				sourceID := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":15},"infra":{"totalHosts":7}}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org1", inventoryJSON))
				Expect(tx.Error).To(BeNil())

				// Create assessment with the sourceID
				assessmentID := uuid.New()
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Test Assessment", "org1", "user1", "John", "Doe", service.SourceTypeAgent, fmt.Sprintf("'%s'", sourceID)))
				Expect(tx.Error).To(BeNil())

				// Add initial inventory
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID.String(), "test", "", false, `{"vcenter_id":"old-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`))
				Expect(tx.Error).To(BeNil())

				// Delete the source (this will set source_id to NULL due to ON DELETE SET NULL)
				tx = gormdb.Exec("DELETE FROM sources WHERE id = ?", sourceID)
				Expect(tx.Error).To(BeNil())

				newName := "Updated Name"
				updatedAssessment, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName)

				// Should succeed and only update name (no new inventory since source_id is now NULL)
				Expect(err).To(BeNil())
				Expect(updatedAssessment).ToNot(BeNil())
				Expect(updatedAssessment.Name).To(Equal("Updated Name"))

				// Verify that no new inventory was created
				var inventoryCount int
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(1)) // Only original inventory
			})
		})

		Context("assessment without sourceID (inventory/rvtools type)", func() {
			It("successfully updates assessment name only (no new inventory)", func() {
				// Create assessment without sourceID (inventory type)
				assessmentID := uuid.New()
				tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Original Name", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
				Expect(tx.Error).To(BeNil())

				// Add initial inventory
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID.String(), "test", "", false, `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`))
				Expect(tx.Error).To(BeNil())

				newName := "Updated Name"
				updatedAssessment, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName)

				Expect(err).To(BeNil())
				Expect(updatedAssessment).ToNot(BeNil())
				Expect(updatedAssessment.Name).To(Equal("Updated Name"))
				Expect(updatedAssessment.UpdatedAt).ToNot(BeNil())

				// Verify that no new inventory was created (only name update)
				var inventoryCount int
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(1)) // Only original inventory
			})

			It("successfully updates rvtools assessment name only", func() {
				// Create assessment without sourceID (rvtools type)
				assessmentID := uuid.New()
				tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Original Name", "org1", "user1", "John", "Doe", service.SourceTypeRvtools, "NULL"))
				Expect(tx.Error).To(BeNil())

				newName := "Updated Name"
				updatedAssessment, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName)

				Expect(err).To(BeNil())
				Expect(updatedAssessment.Name).To(Equal("Updated Name"))
				Expect(updatedAssessment.SourceType).To(Equal(service.SourceTypeRvtools))
			})

			It("maintains only one inventory after multiple updates for non-sourceID assessments", func() {
				// Create assessment without sourceID (inventory type)
				assessmentID := uuid.New()
				tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Original Name", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
				Expect(tx.Error).To(BeNil())

				// Add initial inventory
				tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID.String(), "test", "", false, `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`))
				Expect(tx.Error).To(BeNil())

				// Verify initial state: 1 inventory
				var inventoryCount int
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(1))

				// First update
				newName1 := "Updated Name 1"
				_, err := svc.UpdateAssessment(context.TODO(), assessmentID, &newName1)
				Expect(err).To(BeNil())

				// Should still have only 1 inventory (no new inventory created)
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(1))

				// Second update
				newName2 := "Updated Name 2"
				_, err = svc.UpdateAssessment(context.TODO(), assessmentID, &newName2)
				Expect(err).To(BeNil())

				// Should still have only 1 inventory
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(1))

				// Third update
				newName3 := "Updated Name 3"
				_, err = svc.UpdateAssessment(context.TODO(), assessmentID, &newName3)
				Expect(err).To(BeNil())

				// Should still have only 1 inventory
				tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID).Scan(&inventoryCount)
				Expect(tx.Error).To(BeNil())
				Expect(inventoryCount).To(Equal(1))
			})
		})

		It("fails when assessment does not exist", func() {
			nonExistentID := uuid.New()
			newName := "Updated Name"

			updatedAssessment, err := svc.UpdateAssessment(context.TODO(), nonExistentID, &newName)

			Expect(err).ToNot(BeNil())
			Expect(updatedAssessment).To(BeNil())
			Expect(err.Error()).To(ContainSubstring(fmt.Sprintf("assessment %s not found", nonExistentID)))
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
			gormdb.Exec("DELETE FROM sources;")
		})
	})

	Context("DeleteAssessment", func() {
		It("successfully deletes an assessment", func() {
			assessmentID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "Test Assessment", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			err := svc.DeleteAssessment(context.TODO(), assessmentID)

			Expect(err).To(BeNil())

			// Verify assessment is deleted
			var count int
			tx = gormdb.Raw("SELECT COUNT(*) FROM assessments WHERE id = ?", assessmentID).Scan(&count)
			Expect(tx.Error).To(BeNil())
			Expect(count).To(Equal(0))

			var outboxCount int64
			gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeKafka).Scan(&outboxCount)
			Expect(outboxCount).To(Equal(int64(1)))
		})

		It("fails when assessment does not exist", func() {
			nonExistentID := uuid.New()

			err := svc.DeleteAssessment(context.TODO(), nonExistentID)

			Expect(err).ToNot(BeNil())
			Expect(err.Error()).To(ContainSubstring(fmt.Sprintf("assessment %s not found", nonExistentID)))

			var outboxCount int64
			gormdb.Raw(countOutboxEventsStm).Scan(&outboxCount)
			Expect(outboxCount).To(Equal(int64(0)))
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
			gormdb.Exec("DELETE FROM sources;")
		})
	})

	Context("AssessmentFilter", func() {
		It("creates filter with username and chains methods", func() {
			filter := service.NewAssessmentFilter().
				WithSource(service.SourceTypeInventory).
				WithSourceID("source-123").
				WithNameLike("test").
				WithLimit(10).
				WithOffset(5)

			Expect(filter.Source).To(Equal(service.SourceTypeInventory))
			Expect(filter.SourceID).To(Equal("source-123"))
			Expect(filter.NameLike).To(Equal("test"))
			Expect(filter.Limit).To(Equal(10))
			Expect(filter.Offset).To(Equal(5))
		})
	})

	Context("Transaction rollback tests", func() {
		BeforeEach(func() {
			// Clean up any existing data
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
			gormdb.Exec("DELETE FROM sources;")
		})

		Context("CreateAssessment failures", func() {
			It("rolls back database when assessment creation fails with forbidden source access", func() {
				// Create a source owned by different user
				sourceID := uuid.New()
				inventoryJSON := `{"vcenter_id":"test-vcenter","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`

				tx := gormdb.Exec(fmt.Sprintf(insertSourceStm, sourceID, "test-source", "user1", "org2", inventoryJSON))
				Expect(tx.Error).To(BeNil())

				// Verify source exists
				var sourceCount int64
				gormdb.Table("sources").Count(&sourceCount)
				Expect(sourceCount).To(Equal(int64(1)))

				// Verify no assessments or inventories exist initially
				var assessmentCount, inventoryCount int64
				gormdb.Table("assessments").Count(&assessmentCount)
				gormdb.Table("assessment_inventories").Count(&inventoryCount)
				Expect(assessmentCount).To(Equal(int64(0)))
				Expect(inventoryCount).To(Equal(int64(0)))

				// Attempt to create assessment from source in different org (should fail - authorization check)
				createForm := mappers.AssessmentCreateForm{
					ID:         uuid.New(),
					Name:       "Test Assessment",
					OrgID:      "org1", // Different org than source (org2)
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &sourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				// Verify the operation failed
				Expect(err).ToNot(BeNil())
				Expect(assessment).To(BeNil())
				Expect(err.Error()).To(ContainSubstring("forbidden to create assessment from source id"))

				// Verify database is clean - no assessments or inventories were created
				gormdb.Table("assessments").Count(&assessmentCount)
				gormdb.Table("assessment_inventories").Count(&inventoryCount)
				Expect(assessmentCount).To(Equal(int64(0)))
				Expect(inventoryCount).To(Equal(int64(0)))

				// Verify source still exists (wasn't affected)
				gormdb.Table("sources").Count(&sourceCount)
				Expect(sourceCount).To(Equal(int64(1)))

				// Verify no outbox events were created (transaction rolled back)
				var outboxCount int64
				gormdb.Raw(countOutboxEventsStm).Scan(&outboxCount)
				Expect(outboxCount).To(Equal(int64(0)))
			})

			It("rolls back database when assessment creation fails with missing inventory", func() {
				// Create a source without inventory
				sourceID := uuid.New()

				tx := gormdb.Exec(fmt.Sprintf("INSERT INTO sources (id, name, username, org_id, inventory) VALUES ('%s', '%s', '%s', '%s', NULL);", sourceID, "test-source", "user1", "org1"))
				Expect(tx.Error).To(BeNil())

				// Verify source exists
				var sourceCount int64
				gormdb.Table("sources").Count(&sourceCount)
				Expect(sourceCount).To(Equal(int64(1)))

				// Verify no assessments or inventories exist initially
				var assessmentCount, inventoryCount int64
				gormdb.Table("assessments").Count(&assessmentCount)
				gormdb.Table("assessment_inventories").Count(&inventoryCount)
				Expect(assessmentCount).To(Equal(int64(0)))
				Expect(inventoryCount).To(Equal(int64(0)))

				// Attempt to create assessment with source that has no inventory (should fail)
				createForm := mappers.AssessmentCreateForm{
					ID:         uuid.New(),
					Name:       "Test Assessment",
					OrgID:      "org1",
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &sourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				// Verify the operation failed
				Expect(err).ToNot(BeNil())
				Expect(assessment).To(BeNil())
				Expect(err.Error()).To(ContainSubstring("source has no inventory"))

				// Verify database is clean - no assessments or inventories were created
				gormdb.Table("assessments").Count(&assessmentCount)
				gormdb.Table("assessment_inventories").Count(&inventoryCount)
				Expect(assessmentCount).To(Equal(int64(0)))
				Expect(inventoryCount).To(Equal(int64(0)))

				// Verify source still exists (wasn't affected)
				gormdb.Table("sources").Count(&sourceCount)
				Expect(sourceCount).To(Equal(int64(1)))
			})

			It("rolls back database when assessment creation fails with non-existent source", func() {
				// Use non-existent source ID
				nonExistentSourceID := uuid.New()

				// Verify no data exists initially
				var sourceCount, assessmentCount, inventoryCount int64
				gormdb.Table("sources").Count(&sourceCount)
				gormdb.Table("assessments").Count(&assessmentCount)
				gormdb.Table("assessment_inventories").Count(&inventoryCount)
				Expect(sourceCount).To(Equal(int64(0)))
				Expect(assessmentCount).To(Equal(int64(0)))
				Expect(inventoryCount).To(Equal(int64(0)))

				// Attempt to create assessment with non-existent source (should fail)
				createForm := mappers.AssessmentCreateForm{
					ID:         uuid.New(),
					Name:       "Test Assessment",
					OrgID:      "org1",
					Username:   "user1",
					SourceType: service.SourceTypeAgent,
					SourceID:   &nonExistentSourceID,
				}

				assessment, err := createViaTx(context.TODO(), svc, s, createForm)

				// Verify the operation failed
				Expect(err).ToNot(BeNil())
				Expect(assessment).To(BeNil())

				// Verify database is clean - no assessments or inventories were created
				gormdb.Table("assessments").Count(&assessmentCount)
				gormdb.Table("assessment_inventories").Count(&inventoryCount)
				Expect(assessmentCount).To(Equal(int64(0)))
				Expect(inventoryCount).To(Equal(int64(0)))

				// Verify no sources exist
				gormdb.Table("sources").Count(&sourceCount)
				Expect(sourceCount).To(Equal(int64(0)))
			})
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
			gormdb.Exec("DELETE FROM sources;")
		})
	})

	Context("ShareAssessment", func() {
		var assessmentID uuid.UUID
		var partnerGroupID uuid.UUID

		BeforeEach(func() {
			assessmentID = uuid.New()
			partnerGroupID = uuid.New()

			// Create assessment
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Share Test", "org1", "customer1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			// Create partner group
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner Org', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())
		})

		It("shares assessment when user is a customer with a partner", func() {
			// Create accepted partner customer record
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location, username_org_id) VALUES ('%s', 'customer1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc', '111');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			// Partner group has a member to notify
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO members (id, username, email, group_id, org_id) VALUES ('%s', 'partner-admin', 'admin@partner.com', '%s', '111');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.ShareAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())

			// Verify viewer relation was created
			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ? AND relation = 'viewer' AND subject_namespace = 'org' AND subject_id = ?", assessmentID.String(), partnerGroupID.String()).Scan(&count)
			Expect(count).To(Equal(int64(1)))

			var outboxCount int64
			gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeKafka).Scan(&outboxCount)
			Expect(outboxCount).To(Equal(int64(1)))

			gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeNotification).Scan(&outboxCount)
			Expect(outboxCount).To(Equal(int64(1)))

			var payload string
			tx = gormdb.Raw("SELECT payload FROM outbox_events WHERE event_type = ?", eventwrap.EventTypeNotification).Scan(&payload)
			Expect(tx.Error).To(BeNil())

			var n notification.Notification
			Expect(json.Unmarshal([]byte(payload), &n)).To(Succeed())
			Expect(n.EventType).To(Equal(notification.AssessmentSharedEventType))
			Expect(n.Context["assessment_id"]).To(Equal(assessmentID.String()))
			Expect(n.Recipients).To(HaveLen(1))
			Expect(n.Recipients[0].IgnoreUserPreferences).To(BeTrue())
		})

		It("commits the share but does not emit a notification when the partner group has no members", func() {
			// Accepted partner customer record, but the partner group has no members to notify
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'customer1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.ShareAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())

			// The share itself is committed: viewer relation is created
			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ? AND relation = 'viewer' AND subject_namespace = 'org' AND subject_id = ?", assessmentID.String(), partnerGroupID.String()).Scan(&count)
			Expect(count).To(Equal(int64(1)))

			// The share CloudEvent is committed
			var outboxCount int64
			gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeKafka).Scan(&outboxCount)
			Expect(outboxCount).To(Equal(int64(1)))

			// But no console notification is emitted (would otherwise email the whole org)
			gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeNotification).Scan(&outboxCount)
			Expect(outboxCount).To(Equal(int64(0)))
		})

		It("is idempotent — sharing twice does not error", func() {
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'customer1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.ShareAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())

			err = svc.ShareAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())

			// Still only one relation
			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ? AND relation = 'viewer' AND subject_namespace = 'org'", assessmentID.String()).Scan(&count)
			Expect(count).To(Equal(int64(1)))
		})

		It("returns ErrNotACustomer when user has no partner", func() {
			ctx := ctxWithUser("regular-user", "org1")
			err := svc.ShareAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			var notCustomer *service.ErrNotACustomer
			Expect(errors.As(err, &notCustomer)).To(BeTrue())
		})

		It("returns error when assessment does not exist", func() {
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'customer1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.ShareAssessment(ctx, uuid.New())

			Expect(err).ToNot(BeNil())
			var notFound *service.ErrResourceNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM partners_customers;")
			gormdb.Exec("DELETE FROM members;")
			gormdb.Exec("DELETE FROM groups;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("UnshareAssessment", func() {
		var assessmentID uuid.UUID
		var partnerGroupID uuid.UUID

		BeforeEach(func() {
			assessmentID = uuid.New()
			partnerGroupID = uuid.New()

			// Create assessment
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Unshare Test", "org1", "customer1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			// Create partner group
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner Org', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())

			// Create accepted partner customer record
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'customer1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())
		})

		It("removes viewer relation when assessment is shared", func() {
			// Set up the share first
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "org", partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.UnshareAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())

			// Verify viewer relation was removed
			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ? AND relation = 'viewer' AND subject_namespace = 'org'", assessmentID.String()).Scan(&count)
			Expect(count).To(Equal(int64(0)))

			var outboxCount int64
			gormdb.Raw(countOutboxByTypeStm, eventwrap.EventTypeKafka).Scan(&outboxCount)
			Expect(outboxCount).To(Equal(int64(1)))
		})

		It("is idempotent — unsharing when not shared does not error", func() {
			ctx := ctxWithUser("customer1", "org1")
			err := svc.UnshareAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())
		})

		It("returns ErrNotACustomer when user has no partner", func() {
			ctx := ctxWithUser("regular-user", "org1")
			err := svc.UnshareAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			var notCustomer *service.ErrNotACustomer
			Expect(errors.As(err, &notCustomer)).To(BeTrue())
		})

		It("returns error when assessment does not exist", func() {
			ctx := ctxWithUser("customer1", "org1")
			err := svc.UnshareAssessment(ctx, uuid.New())

			Expect(err).ToNot(BeNil())
			var notFound *service.ErrResourceNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM partners_customers;")
			gormdb.Exec("DELETE FROM members;")
			gormdb.Exec("DELETE FROM groups;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("DeleteVCenterInventory", func() {
		createFixture := func(sourceType string, counts ...int) (uuid.UUID, []uuid.UUID, uuid.UUID) {
			GinkgoHelper()
			assessmentID := uuid.New()
			mainID := uuid.New()
			vcenterIDs := make([]uuid.UUID, len(counts))
			subsets := make([]svcmodel.AssessmentInventory, len(counts))
			total := 0

			newInventory := func(id uuid.UUID, vcenterID string, isSubset bool, vmCount int) svcmodel.AssessmentInventory {
				data, err := json.Marshal(v1alpha1.Inventory{
					VcenterId: vcenterID,
					Clusters:  map[string]v1alpha1.InventoryData{},
					Vcenter: &v1alpha1.InventoryData{
						Vms: v1alpha1.VMs{Total: vmCount},
						Infra: v1alpha1.Infra{
							TotalHosts: vmCount,
							Networks:   make([]v1alpha1.Network, vmCount),
							Datastores: make([]v1alpha1.Datastore, vmCount),
						},
					},
				})
				Expect(err).NotTo(HaveOccurred())
				inventory, err := mappers.AssessmentInventoryFromJSON(id, assessmentID, "inventory", isSubset, data)
				Expect(err).NotTo(HaveOccurred())
				return inventory
			}

			for i, count := range counts {
				vcenterIDs[i] = uuid.New()
				subsets[i] = newInventory(uuid.New(), vcenterIDs[i].String(), true, count)
				total += count
			}
			fixtureForm := mappers.AssessmentCreateForm{
				ID:                assessmentID,
				Name:              "delete-vcenter-test",
				OrgID:             "org1",
				Username:          "user1",
				SourceType:        sourceType,
				MainInventory:     newInventory(mainID, "", false, total),
				SubsetInventories: subsets,
			}
			_, err := s.Assessment().Create(context.TODO(), fixtureForm.ToModel())
			Expect(err).NotTo(HaveOccurred())
			return assessmentID, vcenterIDs, mainID
		}

		AfterEach(func() {
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})

		It("removes the vcenter subset and reaggregates the main inventory", func() {
			assessmentID, vcenterIDs, mainID := createFixture(service.SourceTypeRvtools, 3, 5)
			assessmentSvc := service.NewAssessmentService(s, nil, nil)
			err := assessmentSvc.DeleteVCenterInventory(context.TODO(), assessmentID, vcenterIDs[0])
			Expect(err).To(BeNil())

			assessment, err := assessmentSvc.GetAssessment(context.TODO(), assessmentID)
			Expect(err).To(BeNil())
			Expect(assessment.SubsetInventories).To(HaveLen(1))
			Expect(assessment.SubsetInventories[0].VCenterID).To(Equal(vcenterIDs[1].String()))
			Expect(assessment.SubsetInventories[0].Name).To(Equal("inventory"))
			Expect(assessment.MainInventory.ID).To(Equal(mainID))
			Expect(assessment.MainInventory.Name).To(BeEmpty())
			Expect(assessment.MainInventory.VMsCount).To(Equal(5))
			Expect(assessment.MainInventory.HostsCount).To(Equal(5))
			Expect(assessment.MainInventory.NetworksCount).To(Equal(5))
			Expect(assessment.MainInventory.DatastoresCount).To(Equal(5))
			Expect(assessment.UpdatedAt).NotTo(BeNil())

			ctx := auth.NewTokenContext(context.TODO(), auth.User{Username: "user1", Organization: "org1"})
			summaries, err := assessmentSvc.ListAssessments(ctx, service.NewAssessmentFilter().WithIDs([]uuid.UUID{assessmentID}))
			Expect(err).To(BeNil())
			Expect(summaries).To(HaveLen(1))
			Expect(summaries[0].VMsCount).To(Equal(5))
			Expect(summaries[0].HostsCount).To(Equal(5))
			Expect(summaries[0].NetworksCount).To(Equal(5))
			Expect(summaries[0].DatastoresCount).To(Equal(5))
		})

		It("leaves an empty aggregate after deleting the last subset", func() {
			assessmentID, vcenterIDs, mainID := createFixture(service.SourceTypeRvtools, 3)
			assessmentSvc := service.NewAssessmentService(s, nil, nil)

			Expect(assessmentSvc.DeleteVCenterInventory(context.TODO(), assessmentID, vcenterIDs[0])).To(Succeed())
			assessment, err := assessmentSvc.GetAssessment(context.TODO(), assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(assessment.SubsetInventories).To(BeEmpty())
			Expect(assessment.MainInventory.ID).To(Equal(mainID))
			Expect(assessment.MainInventory.VMsCount).To(BeZero())
		})

		It("returns not found without changing the assessment for an unknown vCenter", func() {
			assessmentID, _, _ := createFixture(service.SourceTypeRvtools, 3, 5)
			assessmentSvc := service.NewAssessmentService(s, nil, nil)

			err := assessmentSvc.DeleteVCenterInventory(context.TODO(), assessmentID, uuid.New())
			var notFound *service.ErrResourceNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
			assessment, err := assessmentSvc.GetAssessment(context.TODO(), assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(assessment.SubsetInventories).To(HaveLen(2))
			Expect(assessment.MainInventory.VMsCount).To(Equal(8))
		})

		It("deletes a subset on a non-RVTools assessment", func() {
			assessmentID, vcenterIDs, _ := createFixture(service.SourceTypeInventory, 3, 5)
			assessmentSvc := service.NewAssessmentService(s, nil, nil)

			Expect(assessmentSvc.DeleteVCenterInventory(context.TODO(), assessmentID, vcenterIDs[0])).To(Succeed())
			assessment, err := assessmentSvc.GetAssessment(context.TODO(), assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(assessment.SubsetInventories).To(HaveLen(1))
			Expect(assessment.MainInventory.VMsCount).To(Equal(5))
		})

		It("rolls back the deletion when saving the aggregate fails", func() {
			assessmentID, vcenterIDs, _ := createFixture(service.SourceTypeRvtools, 3, 5)
			brokenStore := storeWithAssessmentOverride{
				Store:      s,
				assessment: failingInventoryUpsert{Assessment: s.Assessment()},
			}
			assessmentSvc := service.NewAssessmentService(&brokenStore, nil, nil)

			err := assessmentSvc.DeleteVCenterInventory(context.TODO(), assessmentID, vcenterIDs[0])
			Expect(err).To(MatchError(ContainSubstring("forced inventory upsert failure")))

			assessment, err := s.Assessment().Get(context.TODO(), assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(assessment.SubsetInventories).To(HaveLen(2))
			Expect(assessment.MainInventory.VMsCount).To(Equal(8))
		})

		It("returns not found for an unknown assessment", func() {
			assessmentSvc := service.NewAssessmentService(s, nil, nil)
			err := assessmentSvc.DeleteVCenterInventory(context.TODO(), uuid.New(), uuid.New())
			var notFound *service.ErrResourceNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
		})
	})

	Context("AggregateInventories", func() {
		AfterEach(func() {
			gormdb.Exec("DELETE FROM outbox_events;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM snapshots;")
			gormdb.Exec("DELETE FROM assessments;")
		})

		It("aggregates subset inventories and returns main inventory with correct counts", func() {
			mainJSON, _ := json.Marshal(v1alpha1.Inventory{
				VcenterId: "vc-1",
				Clusters:  map[string]v1alpha1.InventoryData{},
				Vcenter: &v1alpha1.InventoryData{
					Vcenter: &v1alpha1.VCenter{Id: "vc-1"},
					Vms:     v1alpha1.VMs{Total: 1},
					Infra:   v1alpha1.Infra{TotalHosts: 1},
				},
			})
			inv1JSON, _ := json.Marshal(v1alpha1.Inventory{
				VcenterId: "vc-1",
				Clusters:  map[string]v1alpha1.InventoryData{},
				Vcenter: &v1alpha1.InventoryData{
					Vcenter: &v1alpha1.VCenter{Id: "vc-1"},
					Vms:     v1alpha1.VMs{Total: 3, CpuCores: v1alpha1.VMResourceBreakdown{Total: 6}},
					Infra:   v1alpha1.Infra{TotalHosts: 1, Datastores: []v1alpha1.Datastore{{DiskId: "ds-1"}}, Networks: []v1alpha1.Network{{Name: "net-1"}}},
				},
			})
			inv2JSON, _ := json.Marshal(v1alpha1.Inventory{
				VcenterId: "vc-1",
				Clusters:  map[string]v1alpha1.InventoryData{},
				Vcenter: &v1alpha1.InventoryData{
					Vcenter: &v1alpha1.VCenter{Id: "vc-1"},
					Vms:     v1alpha1.VMs{Total: 5, CpuCores: v1alpha1.VMResourceBreakdown{Total: 10}},
					Infra:   v1alpha1.Infra{TotalHosts: 2, Datastores: []v1alpha1.Datastore{{DiskId: "ds-2"}, {DiskId: "ds-3"}}, Networks: []v1alpha1.Network{{Name: "net-2"}}},
				},
			})

			mainInv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), uuid.New(), "main", false, mainJSON)
			Expect(err).To(BeNil())

			subset1, err := mappers.AssessmentInventoryFromJSON(uuid.New(), uuid.New(), "file-1", true, inv1JSON)
			Expect(err).To(BeNil())

			subset2, err := mappers.AssessmentInventoryFromJSON(uuid.New(), uuid.New(), "file-2", true, inv2JSON)
			Expect(err).To(BeNil())

			createForm := mappers.AssessmentCreateForm{
				ID:                uuid.New(),
				Name:              "aggregate-test",
				OrgID:             "org1",
				Username:          "user1",
				SourceType:        service.SourceTypeRvtools,
				MainInventory:     mainInv,
				SubsetInventories: []svcmodel.AssessmentInventory{subset1, subset2},
			}
			assessment, err := s.Assessment().Create(context.TODO(), createForm.ToModel())
			Expect(err).To(BeNil())

			result, err := svc.AggregateInventories(context.TODO(), assessment.ID)

			Expect(err).To(BeNil())
			Expect(result).ToNot(BeNil())
			Expect(result.IsSubset).To(BeFalse())
			Expect(result.Name).To(BeEmpty())
			Expect(result.AssessmentID).To(Equal(assessment.ID))
			Expect(result.VMsCount).To(Equal(8))
			Expect(result.HostsCount).To(Equal(3))
			Expect(result.DatastoresCount).To(Equal(3))
			Expect(result.NetworksCount).To(Equal(2))
		})

		It("skips non-subset inventories", func() {
			mainJSON, _ := json.Marshal(v1alpha1.Inventory{
				VcenterId: "vc-1",
				Clusters:  map[string]v1alpha1.InventoryData{},
				Vcenter: &v1alpha1.InventoryData{
					Vcenter: &v1alpha1.VCenter{Id: "vc-1"},
					Vms:     v1alpha1.VMs{Total: 100},
					Infra:   v1alpha1.Infra{TotalHosts: 50},
				},
			})
			subsetJSON, _ := json.Marshal(v1alpha1.Inventory{
				VcenterId: "vc-1",
				Clusters:  map[string]v1alpha1.InventoryData{},
				Vcenter: &v1alpha1.InventoryData{
					Vcenter: &v1alpha1.VCenter{Id: "vc-1"},
					Vms:     v1alpha1.VMs{Total: 7},
					Infra:   v1alpha1.Infra{TotalHosts: 2},
				},
			})

			mainInv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), uuid.New(), "main", false, mainJSON)
			Expect(err).To(BeNil())

			subset, err := mappers.AssessmentInventoryFromJSON(uuid.New(), uuid.New(), "subset-1", true, subsetJSON)
			Expect(err).To(BeNil())

			createForm := mappers.AssessmentCreateForm{
				ID:                uuid.New(),
				Name:              "skip-main-test",
				OrgID:             "org1",
				Username:          "user1",
				SourceType:        service.SourceTypeRvtools,
				MainInventory:     mainInv,
				SubsetInventories: []svcmodel.AssessmentInventory{subset},
			}
			assessment, err := s.Assessment().Create(context.TODO(), createForm.ToModel())
			Expect(err).To(BeNil())

			result, err := svc.AggregateInventories(context.TODO(), assessment.ID)

			Expect(err).To(BeNil())
			Expect(result.VMsCount).To(Equal(7))
			Expect(result.HostsCount).To(Equal(2))
		})

		It("returns error when assessment does not exist", func() {
			_, err := svc.AggregateInventories(context.TODO(), uuid.New())

			Expect(err).ToNot(BeNil())
			var notFound *service.ErrResourceNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
		})
	})
})
