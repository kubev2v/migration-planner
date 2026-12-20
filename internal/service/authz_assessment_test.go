package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"

	v1alpha1 "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/config"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/integrations/iam"
)

const (
	insertRelationStm = "INSERT INTO relations (resource, resource_id, relation, subject_namespace, subject_id) VALUES ('%s', '%s', '%s', '%s', '%s');"
)

func ctxWithUser(username, org string) context.Context {
	return auth.NewTokenContext(context.Background(), auth.User{
		Username:     username,
		Organization: org,
	})
}

var _ = Describe("authz assessment service", Ordered, func() {
	var (
		s           store.Store
		gormdb      *gorm.DB
		svc         service.AssessmentServicer
		accountsSvc *service.AccountsService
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
		accountsSvc = service.NewAccountsService(s, iamService)
		inner := service.NewAssessmentService(s, nil, accountsSvc)
		svc = service.NewAuthzAssessmentService(inner, s, accountsSvc)
	})

	AfterAll(func() {
		_ = s.Close()
	})

	Context("inventory access", func() {
		var assessmentID, vcenterID, groupID uuid.UUID
		BeforeEach(func() {
			assessmentID, vcenterID = uuid.New(), uuid.New()
			Expect(gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Inventory access", "org1", "owner", "John", "Doe", service.SourceTypeAgent, "NULL")).Error).To(Succeed())
			Expect(gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID, "main", vcenterID, false, `{"clusters":{"cluster-1":{"vms":{"total":10}}}}`)).Error).To(Succeed())
			groupID = uuid.New()
			Expect(gormdb.Create(&model.AssessmentInventory{
				ID:           groupID,
				AssessmentID: assessmentID,
				VCenterID:    vcenterID.String(),
				Name:         "group-1",
				IsSubset:     true,
				Version:      model.InventoryVersionV2,
				Inventory:    []byte(`{"vcenter":{"vms":{"total":10}}}`),
			}).Error).To(Succeed())
			Expect(gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "reader")).Error).NotTo(HaveOccurred())
		})
		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations WHERE resource_id = ?", assessmentID.String())
			Expect(s.Assessment().Delete(context.Background(), assessmentID)).To(Succeed())
		})

		It("permits a reader to retrieve inventories", func() {
			ctx := ctxWithUser("reader", "org1")
			inventory, inventoryErr := svc.GetVcenterInventory(ctx, assessmentID, vcenterID)
			cluster, clusterErr := svc.GetClusterInventory(ctx, assessmentID, vcenterID, "cluster-1")
			Expect(inventoryErr).NotTo(HaveOccurred())
			Expect(inventory.VCenterID).To(Equal(vcenterID.String()))
			Expect(clusterErr).NotTo(HaveOccurred())
			Expect(cluster.Vms.Total).To(Equal(10))
			group, groupErr := svc.GetSubsetGroupInventory(ctx, assessmentID, groupID)
			Expect(groupErr).NotTo(HaveOccurred())
			Expect(group.ID).To(Equal(groupID))
		})

		It("denies an unprivileged user from retrieving inventories", func() {
			ctx := ctxWithUser("unauthorized-user", "org1")
			inventory, inventoryErr := svc.GetVcenterInventory(ctx, assessmentID, vcenterID)
			Expect(inventory).To(BeNil())
			var inventoryForbidden *service.ErrForbidden
			Expect(errors.As(inventoryErr, &inventoryForbidden)).To(BeTrue())
			cluster, clusterErr := svc.GetClusterInventory(ctx, assessmentID, vcenterID, "cluster-1")
			Expect(cluster).To(BeNil())
			var clusterForbidden *service.ErrForbidden
			Expect(errors.As(clusterErr, &clusterForbidden)).To(BeTrue())
			group, groupErr := svc.GetSubsetGroupInventory(ctx, assessmentID, groupID)
			Expect(group).To(BeNil())
			var groupForbidden *service.ErrForbidden
			Expect(errors.As(groupErr, &groupForbidden)).To(BeTrue())
		})
	})

	Context("ListAssessments", func() {
		BeforeEach(func() {
			// Create assessments for different users
			a1 := uuid.New()
			a2 := uuid.New()
			a3 := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, a1, "Assessment 1", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, a2, "Assessment 2", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, a3, "Assessment 3", "org2", "user2", "Jane", "Smith", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			// user1 owns a1 and a2
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", a1, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", a2, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())
			// user2 owns a3
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", a3, "owner", "user", "user2"))
			Expect(tx.Error).To(BeNil())
		})

		It("returns only assessments the user has relations to", func() {
			ctx := ctxWithUser("user1", "org1")
			filter := service.NewAssessmentFilter()

			assessments, err := svc.ListAssessments(ctx, filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(2))
			for _, a := range assessments {
				Expect(a.Username).To(Equal("user1"))
			}
		})

		It("returns empty list when user has no relations", func() {
			ctx := ctxWithUser("unknown-user", "org1")
			filter := service.NewAssessmentFilter()

			assessments, err := svc.ListAssessments(ctx, filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(BeEmpty())
		})

		It("viewer relation grants read access for listing", func() {
			// Give user3 viewer access to one of user1's assessments
			var resourceID string
			tx := gormdb.Raw("SELECT resource_id FROM relations WHERE subject_id = 'user1' LIMIT 1").Scan(&resourceID)
			Expect(tx.Error).To(BeNil())

			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", resourceID, "viewer", "user", "user3"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user3", "org1")
			filter := &service.AssessmentFilter{}

			assessments, err := svc.ListAssessments(ctx, filter)

			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(1))
		})

		It("regular owner gets share and edit stripped, viewer gets read", func() {
			var resourceID string
			tx := gormdb.Raw("SELECT resource_id FROM relations WHERE subject_id = 'user1' LIMIT 1").Scan(&resourceID)
			Expect(tx.Error).To(BeNil())

			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", resourceID, "viewer", "user", "user3"))
			Expect(tx.Error).To(BeNil())

			// Regular owner does not see share or edit
			ctx := ctxWithUser("user1", "org1")
			filter := service.NewAssessmentFilter()
			assessments, err := svc.ListAssessments(ctx, filter)
			Expect(err).To(BeNil())
			for _, a := range assessments {
				Expect(a.Permissions).To(ConsistOf(svcmodel.ReadPermission, svcmodel.DeletePermission))
			}

			// Viewer sees only read
			ctx = ctxWithUser("user3", "org1")
			filter = &service.AssessmentFilter{}
			assessments, err = svc.ListAssessments(ctx, filter)
			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(1))
			Expect(assessments[0].Permissions).To(ConsistOf(svcmodel.ReadPermission))
		})

		It("customer owner keeps share permission", func() {
			partnerGroupID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'user1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user1", "org1")
			filter := service.NewAssessmentFilter()
			assessments, err := svc.ListAssessments(ctx, filter)
			Expect(err).To(BeNil())
			for _, a := range assessments {
				Expect(a.Permissions).To(ConsistOf(svcmodel.ReadPermission, svcmodel.SharePermission, svcmodel.DeletePermission))
			}

			gormdb.Exec("DELETE FROM partners_customers")
			gormdb.Exec("DELETE FROM groups")
		})

		It("partner owner gets share stripped like regular", func() {
			partnerGroupID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO members (id, username, email, group_id) VALUES ('%s', 'user1', 'user1@test.com', '%s');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user1", "org1")
			filter := service.NewAssessmentFilter()
			assessments, err := svc.ListAssessments(ctx, filter)
			Expect(err).To(BeNil())
			for _, a := range assessments {
				Expect(a.Permissions).To(ConsistOf(svcmodel.ReadPermission, svcmodel.DeletePermission))
			}

			gormdb.Exec("DELETE FROM members")
			gormdb.Exec("DELETE FROM groups")
		})

		It("returns sharing state for owner and viewer", func() {
			partnerGroupID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Share Partner', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())

			var resourceID string
			tx = gormdb.Raw("SELECT resource_id FROM relations WHERE subject_id = 'user1' LIMIT 1").Scan(&resourceID)
			Expect(tx.Error).To(BeNil())

			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", resourceID, "viewer", "org", partnerGroupID))
			Expect(tx.Error).To(BeNil())

			// Owner sees sharedWith with resolved group name
			ctx := ctxWithUser("user1", "org1")
			filter := service.NewAssessmentFilter()
			assessments, err := svc.ListAssessments(ctx, filter)
			Expect(err).To(BeNil())

			var shared *svcmodel.AssessmentSummary
			for i, a := range assessments {
				if a.ID.String() == resourceID {
					shared = &assessments[i]
				}
			}
			Expect(shared).ToNot(BeNil())
			Expect(shared.Sharing).ToNot(BeNil())
			Expect(shared.Sharing.IsShared).To(BeTrue())
			Expect(shared.Sharing.SharedWith).To(HaveLen(1))
			Expect(shared.Sharing.SharedWith[0].Type).To(Equal("group"))
			Expect(shared.Sharing.SharedWith[0].ID).To(Equal(partnerGroupID.String()))
			Expect(shared.Sharing.SharedWith[0].Name).To(Equal("Share Partner"))
			Expect(shared.Sharing.SharedBy).To(BeNil())

			// Viewer sees sharedBy with owner name
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "org", partnerGroupID, "member", "user", "partner-user"))
			Expect(tx.Error).To(BeNil())

			ctx = ctxWithUser("partner-user", "org1")
			filter = &service.AssessmentFilter{}
			assessments, err = svc.ListAssessments(ctx, filter)
			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(1))
			Expect(assessments[0].Sharing).ToNot(BeNil())
			Expect(assessments[0].Sharing.IsShared).To(BeTrue())
			Expect(assessments[0].Sharing.SharedWith).To(BeEmpty())
			Expect(assessments[0].Sharing.SharedBy).ToNot(BeNil())
			Expect(assessments[0].Sharing.SharedBy.Type).To(Equal("username"))
			Expect(assessments[0].Sharing.SharedBy.ID).To(Equal("user1"))
			Expect(assessments[0].Sharing.SharedBy.Name).To(Equal("John Doe"))

			gormdb.Exec("DELETE FROM members")
			gormdb.Exec("DELETE FROM groups")
		})

		Context("after partner group deletion", func() {
			var partnerGroupID, sharedID uuid.UUID
			customerCtx := ctxWithUser("user1", "org1")

			BeforeEach(func() {
				partnerGroupID = uuid.New()
				Expect(gormdb.Exec(fmt.Sprintf(insertAccountsGroupStm, partnerGroupID, "Partner", "desc", "partner", "icon", "Acme", "NULL")).Error).To(Succeed())
				Expect(gormdb.Exec(fmt.Sprintf(insertAccountsMemberStm, uuid.New(), "partner-user", "partner@example.com", partnerGroupID)).Error).To(Succeed())
				Expect(gormdb.Exec(insertAccountsPartnerCustomerStm, uuid.New(), "user1", partnerGroupID, "accepted", "Customer", "Contact", "555-0100", "customer@example.com", "Location").Error).To(Succeed())
				Expect(gormdb.Exec(fmt.Sprintf(insertRelationStm, "org", partnerGroupID, "member", "user", "partner-user")).Error).To(Succeed())

				Expect(gormdb.Raw("SELECT id FROM assessments WHERE username = 'user1' ORDER BY id LIMIT 1").Row().Scan(&sharedID)).To(Succeed())
				By("sharing one of the customer's two assessments with their partner")
				Expect(svc.ShareAssessment(customerCtx, sharedID)).To(Succeed())
			})

			AfterEach(func() {
				Expect(gormdb.Exec("DELETE FROM groups WHERE id = ?", partnerGroupID).Error).To(Succeed())
			})

			It("keeps shared and unrelated assessments listable after deleting the partner group", func() {
				assessments, err := svc.ListAssessments(customerCtx, service.NewAssessmentFilter())
				Expect(err).NotTo(HaveOccurred())
				Expect(assessments).To(HaveLen(2))
				Expect(assessments).To(ContainElement(And(
					HaveField("ID", sharedID), HaveField("Sharing", HaveValue(HaveField("IsShared", true))),
				)))

				By("deleting the group through the accounts service")
				Expect(accountsSvc.DeleteGroup(context.Background(), partnerGroupID)).To(Succeed())

				assessments, err = svc.ListAssessments(customerCtx, service.NewAssessmentFilter())
				Expect(err).NotTo(HaveOccurred())
				Expect(assessments).To(HaveLen(2))
				Expect(assessments).To(ContainElement(HaveField("ID", sharedID)))
				for _, assessment := range assessments {
					Expect(assessment.Sharing).NotTo(BeNil())
					Expect(assessment.Sharing.IsShared).To(BeFalse())
					Expect(assessment.Sharing.SharedWith).To(BeEmpty())
				}
			})
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("GetAssessment", func() {
		var assessmentID uuid.UUID

		BeforeEach(func() {
			assessmentID = uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Test Assessment", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
		})

		It("returns assessment when user has read permission (owner)", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user1", "org1")
			assessment, err := svc.GetAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())
			Expect(assessment).ToNot(BeNil())
			Expect(assessment.ID).To(Equal(assessmentID))
		})

		It("returns assessment when user has viewer relation", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "viewer-user"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("viewer-user", "org1")
			assessment, err := svc.GetAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())
			Expect(assessment).ToNot(BeNil())
			Expect(assessment.ID).To(Equal(assessmentID))
		})

		It("returns ErrForbidden when user has no permission", func() {
			ctx := ctxWithUser("unauthorized-user", "org1")
			assessment, err := svc.GetAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			Expect(assessment).To(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())
		})

		It("regular owner gets share and edit stripped, viewer gets read", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "viewer-user"))
			Expect(tx.Error).To(BeNil())

			// Regular owner does not see share or edit
			ctx := ctxWithUser("user1", "org1")
			assessment, err := svc.GetAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())
			Expect(assessment.Permissions).To(ConsistOf(svcmodel.ReadPermission, svcmodel.DeletePermission))

			// Viewer sees only read
			ctx = ctxWithUser("viewer-user", "org1")
			assessment, err = svc.GetAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())
			Expect(assessment.Permissions).To(ConsistOf(svcmodel.ReadPermission))
		})

		It("customer owner keeps share permission", func() {
			partnerGroupID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'user1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user1", "org1")
			assessment, err := svc.GetAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())
			Expect(assessment.Permissions).To(ConsistOf(svcmodel.ReadPermission, svcmodel.SharePermission, svcmodel.DeletePermission))

			gormdb.Exec("DELETE FROM partners_customers")
			gormdb.Exec("DELETE FROM groups")
		})

		It("partner owner gets share stripped like regular", func() {
			partnerGroupID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO members (id, username, email, group_id) VALUES ('%s', 'user1', 'user1@test.com', '%s');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user1", "org1")
			assessment, err := svc.GetAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())
			Expect(assessment.Permissions).To(ConsistOf(svcmodel.ReadPermission, svcmodel.DeletePermission))

			gormdb.Exec("DELETE FROM members")
			gormdb.Exec("DELETE FROM groups")
		})

		It("returns sharing state for owner and viewer", func() {
			partnerGroupID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Get Partner', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())

			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "org", partnerGroupID))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "viewer-user"))
			Expect(tx.Error).To(BeNil())

			// Owner sees sharedWith with resolved names
			ctx := ctxWithUser("user1", "org1")
			assessment, err := svc.GetAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())
			Expect(assessment.Sharing).ToNot(BeNil())
			Expect(assessment.Sharing.IsShared).To(BeTrue())
			Expect(assessment.Sharing.SharedWith).To(HaveLen(2))
			Expect(assessment.Sharing.SharedBy).To(BeNil())

			for _, s := range assessment.Sharing.SharedWith {
				if s.Type == "group" {
					Expect(s.Name).To(Equal("Get Partner"))
				}
			}

			// Viewer sees sharedBy with owner name
			ctx = ctxWithUser("viewer-user", "org1")
			assessment, err = svc.GetAssessment(ctx, assessmentID)
			Expect(err).To(BeNil())
			Expect(assessment.Sharing).ToNot(BeNil())
			Expect(assessment.Sharing.IsShared).To(BeTrue())
			Expect(assessment.Sharing.SharedWith).To(BeEmpty())
			Expect(assessment.Sharing.SharedBy).ToNot(BeNil())
			Expect(assessment.Sharing.SharedBy.Type).To(Equal("username"))
			Expect(assessment.Sharing.SharedBy.ID).To(Equal("user1"))
			Expect(assessment.Sharing.SharedBy.Name).To(Equal("John Doe"))

			gormdb.Exec("DELETE FROM members")
			gormdb.Exec("DELETE FROM groups")
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("CreateAssessment", func() {
		It("creates assessment and writes owner relation atomically", func() {
			inventoryJSON, _ := json.Marshal(v1alpha1.Inventory{
				VcenterId: "test-vcenter",
				Vcenter: &v1alpha1.InventoryData{
					Vms:   v1alpha1.VMs{Total: 10},
					Infra: v1alpha1.Infra{TotalHosts: 5},
				},
			})

			testID := uuid.New()
			inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), testID, "Authz Assessment", false, inventoryJSON)
			Expect(err).To(BeNil())
			createForm := mappers.AssessmentCreateForm{
				ID:            testID,
				Name:          "Authz Assessment",
				OrgID:         "org1",
				Username:      "user1",
				SourceType:    service.SourceTypeInventory,
				MainInventory: inv,
			}

			ctx := ctxWithUser("user1", "org1")
			assessment, err := svc.CreateAssessment(ctx, createForm)

			Expect(err).To(BeNil())
			Expect(assessment).ToNot(BeNil())
			Expect(assessment.ID).To(Equal(testID))

			// Verify owner relation was created
			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ? AND relation = 'owner' AND subject_id = 'user1'", testID.String()).Scan(&count)
			Expect(count).To(Equal(int64(1)))
		})

		It("the created assessment is visible via ListAssessments", func() {
			inventoryJSON, _ := json.Marshal(v1alpha1.Inventory{
				VcenterId: "test-vcenter",
				Vcenter: &v1alpha1.InventoryData{
					Vms:   v1alpha1.VMs{Total: 10},
					Infra: v1alpha1.Infra{TotalHosts: 5},
				},
			})

			inv, err := mappers.AssessmentInventoryFromJSON(uuid.New(), uuid.New(), "Visible Assessment", false, inventoryJSON)
			Expect(err).To(BeNil())
			createForm := mappers.AssessmentCreateForm{
				ID:            uuid.New(),
				Name:          "Visible Assessment",
				OrgID:         "org1",
				Username:      "user1",
				SourceType:    service.SourceTypeInventory,
				MainInventory: inv,
			}

			ctx := ctxWithUser("user1", "org1")
			_, err = svc.CreateAssessment(ctx, createForm)
			Expect(err).To(BeNil())

			// List should find it through authz
			filter := &service.AssessmentFilter{}
			assessments, err := svc.ListAssessments(ctx, filter)
			Expect(err).To(BeNil())
			Expect(assessments).To(HaveLen(1))
			Expect(assessments[0].Name).To(Equal("Visible Assessment"))
		})

		It("rolls back both assessment and relation on inner service failure", func() {
			createForm := mappers.AssessmentCreateForm{
				ID:         uuid.New(),
				Name:       "Fail Assessment",
				OrgID:      "org1",
				Username:   "user1",
				SourceType: service.SourceTypeAgent,
				SourceID:   func() *uuid.UUID { id := uuid.New(); return &id }(), // non-existent source
			}

			ctx := ctxWithUser("user1", "org1")
			assessment, err := svc.CreateAssessment(ctx, createForm)

			Expect(err).ToNot(BeNil())
			Expect(assessment).To(BeNil())

			// Verify no relation was leaked
			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ?", createForm.ID.String()).Scan(&count)
			Expect(count).To(Equal(int64(0)))

			// Verify no assessment was leaked
			gormdb.Raw("SELECT COUNT(*) FROM assessments WHERE id = ?", createForm.ID).Scan(&count)
			Expect(count).To(Equal(int64(0)))
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("UpdateAssessment", func() {
		var assessmentID uuid.UUID

		BeforeEach(func() {
			assessmentID = uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Original Name", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, assessmentID, "test", "", false, `{"vcenter_id":"test","vcenter":{"vms":{"total":10},"infra":{"totalHosts":5}}}`))
			Expect(tx.Error).To(BeNil())
		})

		It("updates when user has edit permission (owner)", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user1", "org1")
			newName := "Updated Name"
			assessment, err := svc.UpdateAssessment(ctx, assessmentID, &newName)

			Expect(err).To(BeNil())
			Expect(assessment).ToNot(BeNil())
			Expect(assessment.Name).To(Equal("Updated Name"))
		})

		It("returns ErrForbidden when user has only viewer relation", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "viewer-user"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("viewer-user", "org1")
			newName := "Should Fail"
			assessment, err := svc.UpdateAssessment(ctx, assessmentID, &newName)

			Expect(err).ToNot(BeNil())
			Expect(assessment).To(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())
		})

		It("returns ErrForbidden when user has no relation", func() {
			ctx := ctxWithUser("unauthorized-user", "org1")
			newName := "Should Fail"
			assessment, err := svc.UpdateAssessment(ctx, assessmentID, &newName)

			Expect(err).ToNot(BeNil())
			Expect(assessment).To(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("DeleteAssessment", func() {
		var assessmentID uuid.UUID

		BeforeEach(func() {
			assessmentID = uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "To Delete", "org1", "user1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
		})

		It("deletes assessment and cleans up relations when user has delete permission", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("user1", "org1")
			err := svc.DeleteAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())

			// Verify assessment is deleted
			var assessmentCount int64
			gormdb.Raw("SELECT COUNT(*) FROM assessments WHERE id = ?", assessmentID).Scan(&assessmentCount)
			Expect(assessmentCount).To(Equal(int64(0)))

			// Verify relations are cleaned up
			var relationCount int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ?", assessmentID.String()).Scan(&relationCount)
			Expect(relationCount).To(Equal(int64(0)))
		})

		It("returns ErrForbidden when user has only viewer relation", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "viewer-user"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("viewer-user", "org1")
			err := svc.DeleteAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())

			// Verify assessment still exists
			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM assessments WHERE id = ?", assessmentID).Scan(&count)
			Expect(count).To(Equal(int64(1)))
		})

		It("returns ErrForbidden when user has no relation", func() {
			ctx := ctxWithUser("unauthorized-user", "org1")
			err := svc.DeleteAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("DeleteVCenterInventory", func() {
		var assessmentID, vcenterID uuid.UUID

		BeforeEach(func() {
			assessmentID = uuid.New()
			vcenterID = uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "VCenter Delete", "org1", "user1", "John", "Doe", service.SourceTypeRvtools, "NULL"))
			Expect(tx.Error).To(BeNil())

			tx = gormdb.Exec(
				"INSERT INTO assessment_inventories (id, assessment_id, name, is_subset, vcenter_id, vms_count, hosts_count, networks_count, datastores_count, version, inventory) VALUES (?, ?, ?, false, '', 3, 0, 0, 0, 2, ?)",
				uuid.New(), assessmentID, "main", `{"vcenter_id":"","vcenter":{"vms":{"total":3},"infra":{}}}`,
			)
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(
				"INSERT INTO assessment_inventories (id, assessment_id, name, is_subset, vcenter_id, vms_count, hosts_count, networks_count, datastores_count, version, inventory) VALUES (?, ?, ?, true, ?, 3, 0, 0, 0, 2, ?)",
				uuid.New(), assessmentID, "subset", vcenterID.String(), fmt.Sprintf(`{"vcenter_id":%q,"vcenter":{"vms":{"total":3},"infra":{}}}`, vcenterID.String()),
			)
			Expect(tx.Error).To(BeNil())
		})

		It("allows the owner to delete the vCenter inventory", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())

			err := svc.DeleteVCenterInventory(ctxWithUser("user1", "org1"), assessmentID, vcenterID)
			Expect(err).NotTo(HaveOccurred())

			var count int64
			Expect(gormdb.Table("assessment_inventories").Where("assessment_id = ? AND is_subset", assessmentID).Count(&count).Error).To(BeNil())
			Expect(count).To(Equal(int64(0)))
		})

		It("rejects a viewer without deleting the inventory", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "viewer-user"))
			Expect(tx.Error).To(BeNil())

			err := svc.DeleteVCenterInventory(ctxWithUser("viewer-user", "org1"), assessmentID, vcenterID)
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())

			var count int64
			Expect(gormdb.Table("assessment_inventories").Where("assessment_id = ? AND is_subset", assessmentID).Count(&count).Error).To(BeNil())
			Expect(count).To(Equal(int64(1)))
		})

		It("rejects a user with no assessment relation", func() {
			err := svc.DeleteVCenterInventory(ctxWithUser("unrelated-user", "org1"), assessmentID, vcenterID)
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())

			var count int64
			Expect(gormdb.Table("assessment_inventories").Where("assessment_id = ? AND is_subset", assessmentID).Count(&count).Error).To(BeNil())
			Expect(count).To(Equal(int64(1)))
		})

		It("returns not found for a missing assessment", func() {
			err := svc.DeleteVCenterInventory(ctxWithUser("user1", "org1"), uuid.New(), vcenterID)
			var notFound *service.ErrResourceNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
		})

		It("returns not found for a missing vCenter after checking permission", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "user1"))
			Expect(tx.Error).To(BeNil())

			err := svc.DeleteVCenterInventory(ctxWithUser("user1", "org1"), assessmentID, uuid.New())
			var notFound *service.ErrResourceNotFound
			Expect(errors.As(err, &notFound)).To(BeTrue())
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})

	Context("ShareAssessment", func() {
		var assessmentID uuid.UUID
		var partnerGroupID uuid.UUID

		BeforeEach(func() {
			assessmentID = uuid.New()
			partnerGroupID = uuid.New()

			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Share Authz Test", "org1", "customer1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			// Create partner group and accepted customer
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner Org', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'customer1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())
		})

		It("shares when user is owner", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "customer1"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.ShareAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())

			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ? AND relation = 'viewer' AND subject_namespace = 'org' AND subject_id = ?", assessmentID.String(), partnerGroupID.String()).Scan(&count)
			Expect(count).To(Equal(int64(1)))
		})

		It("returns ErrForbidden when user has no share permission", func() {
			// viewer relation does not grant share permission
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "user", "customer1"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.ShareAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())
		})

		It("returns ErrForbidden when user has no relation at all", func() {
			ctx := ctxWithUser("customer1", "org1")
			err := svc.ShareAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM partners_customers;")
			gormdb.Exec("DELETE FROM members;")
			gormdb.Exec("DELETE FROM groups;")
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

			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID, "Unshare Authz Test", "org1", "customer1", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			// Create partner group and accepted customer
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO groups (id, name, description, kind, icon, company, parent_id) VALUES ('%s', 'Partner Org', 'desc', 'partner', 'icon', 'Acme', NULL);", partnerGroupID))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO partners_customers (id, username, partner_id, request_status, name, contact_name, contact_phone, email, location) VALUES ('%s', 'customer1', '%s', 'accepted', 'Name', 'Contact', '555', 'c@e.com', 'Loc');", uuid.New(), partnerGroupID))
			Expect(tx.Error).To(BeNil())

			// Share the assessment first
			tx = gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "viewer", "org", partnerGroupID))
			Expect(tx.Error).To(BeNil())
		})

		It("unshares when user is owner", func() {
			tx := gormdb.Exec(fmt.Sprintf(insertRelationStm, "assessment", assessmentID, "owner", "user", "customer1"))
			Expect(tx.Error).To(BeNil())

			ctx := ctxWithUser("customer1", "org1")
			err := svc.UnshareAssessment(ctx, assessmentID)

			Expect(err).To(BeNil())

			var count int64
			gormdb.Raw("SELECT COUNT(*) FROM relations WHERE resource = 'assessment' AND resource_id = ? AND relation = 'viewer' AND subject_namespace = 'org'", assessmentID.String()).Scan(&count)
			Expect(count).To(Equal(int64(0)))
		})

		It("returns ErrForbidden when user is only a viewer", func() {
			ctx := ctxWithUser("customer1", "org1")
			err := svc.UnshareAssessment(ctx, assessmentID)

			Expect(err).ToNot(BeNil())
			var forbidden *service.ErrForbidden
			Expect(errors.As(err, &forbidden)).To(BeTrue())
		})

		AfterEach(func() {
			gormdb.Exec("DELETE FROM relations;")
			gormdb.Exec("DELETE FROM partners_customers;")
			gormdb.Exec("DELETE FROM members;")
			gormdb.Exec("DELETE FROM groups;")
			gormdb.Exec("DELETE FROM assessment_inventories;")
			gormdb.Exec("DELETE FROM assessments;")
		})
	})
})
