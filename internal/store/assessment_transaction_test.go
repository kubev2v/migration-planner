package store_test

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/config"
	"github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/store"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const countStagedInventoriesStm = "SELECT COUNT(*) FROM assessment_transaction_inventory WHERE transaction_id = ?"

var _ = Describe("assessment transaction store", Ordered, func() {
	var (
		s         store.Store
		ctx       context.Context
		input     model.AssessmentTransaction
		inventory model.AssessmentInventory
	)

	BeforeAll(func() {
		cfg, err := config.New()
		Expect(err).NotTo(HaveOccurred())
		db, err := store.InitDB(cfg)
		Expect(err).NotTo(HaveOccurred())
		s = store.NewStore(db)
		DeferCleanup(s.Close)
	})

	BeforeEach(func() {
		var err error
		ctx, err = s.NewTransactionContext(context.Background())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, err := store.Rollback(ctx)
			Expect(err).NotTo(HaveOccurred())
		})

		testID := uuid.NewString()
		input = model.AssessmentTransaction{
			AssessmentID:   uuid.New(),
			AssessmentName: "rvtools-" + testID,
			OrgID:          "org-" + testID,
			Username:       "owner",
			OwnerFirstName: "Jane",
			OwnerLastName:  "Doe",
			Operation:      model.AssessmentCreate,
			ExpiresAt:      time.Now().UTC().Add(time.Hour).Truncate(time.Second),
		}
		inventory = model.NewAssessmentInventory(uuid.Nil, input.AssessmentID, "first vCenter", model.InventoryVersionV2, true, model.Inventory{
			Clusters:  map[string]model.InventoryData{},
			VcenterId: "vc-1",
			Vcenter:   &model.InventoryData{Vms: model.VMs{Total: 3}},
		})
	})

	Context("Create and Get", func() {
		It("generates the draft ID and loads the staged inventory", func() {
			draft, err := s.Transaction().Create(ctx, input)
			Expect(err).NotTo(HaveOccurred())
			Expect(draft.ID).NotTo(Equal(uuid.Nil))
			Expect(draft.CreatedAt).NotTo(BeZero())
			Expect(s.Transaction().UpsertInventories(ctx, draft.ID, inventory)).To(Succeed())

			stored, err := s.Transaction().Get(ctx, draft.ID)

			Expect(err).NotTo(HaveOccurred())
			Expect(stored.AssessmentID).To(Equal(input.AssessmentID))
			Expect(stored.AssessmentName).To(Equal(input.AssessmentName))
			Expect(stored.OrgID).To(Equal(input.OrgID))
			Expect(stored.Username).To(Equal(input.Username))
			Expect(stored.OwnerFirstName).To(Equal(input.OwnerFirstName))
			Expect(stored.OwnerLastName).To(Equal(input.OwnerLastName))
			Expect(stored.Operation).To(Equal(input.Operation))
			Expect(stored.ExpiresAt).To(BeTemporally("==", input.ExpiresAt))
			Expect(stored.Inventories).To(HaveLen(1))
			loaded := stored.Inventories[0]
			Expect(loaded.ID).NotTo(Equal(uuid.Nil))
			Expect(loaded.AssessmentID).To(Equal(input.AssessmentID))
			Expect(loaded.VCenterID).To(Equal(inventory.VCenterID))
			Expect(loaded.Version).To(Equal(inventory.Version))
			Expect(loaded.Inventory).To(Equal(inventory.Inventory))
		})

		It("returns record not found for an unknown transaction ID", func() {
			_, err := s.Transaction().Get(ctx, uuid.New())

			Expect(err).To(MatchError(store.ErrRecordNotFound))
		})

		It("rejects a second transaction for the same assessment ID", func() {
			_, err := s.Transaction().Create(ctx, input)
			Expect(err).NotTo(HaveOccurred())
			duplicate := input
			duplicate.AssessmentName += "-different"
			duplicate.Operation = model.AssessmentUpdate

			_, err = s.Transaction().Create(ctx, duplicate)

			Expect(err).To(MatchError(store.ErrDuplicateKey))
		})

		It("rejects a same-name create draft for the same org and user", func() {
			_, err := s.Transaction().Create(ctx, input)
			Expect(err).NotTo(HaveOccurred())
			duplicate := input
			duplicate.AssessmentID = uuid.New()

			_, err = s.Transaction().Create(ctx, duplicate)

			Expect(err).To(MatchError(store.ErrDuplicateKey))
		})
	})

	It("combines filters for assessment IDs, names, org, user, and operation", func() {
		second := input
		second.AssessmentName += "-second"
		unlistedID := input
		unlistedID.AssessmentName += "-unlisted-id"
		unlistedName := input
		unlistedName.AssessmentName += "-unlisted-name"
		otherOrg := input
		otherOrg.OrgID += "-other"
		otherUser := input
		otherUser.Username = "another-user"
		update := input
		update.Operation = model.AssessmentUpdate
		for _, draft := range []*model.AssessmentTransaction{&second, &unlistedID, &unlistedName, &otherOrg, &otherUser, &update} {
			draft.AssessmentID = uuid.New()
		}
		for _, draft := range []model.AssessmentTransaction{input, second, unlistedID, unlistedName, otherOrg, otherUser, update} {
			_, err := s.Transaction().Create(ctx, draft)
			Expect(err).NotTo(HaveOccurred())
		}

		filter := store.NewAssessmentTransactionQueryFilter().
			WithAssessmentIDs(input.AssessmentID, second.AssessmentID, unlistedName.AssessmentID, otherOrg.AssessmentID, otherUser.AssessmentID, update.AssessmentID).
			WithAssessmentNames(input.AssessmentName, second.AssessmentName, unlistedID.AssessmentName).
			WithOrgID(input.OrgID).
			WithUsername(input.Username).
			WithOperation(input.Operation.String())
		drafts, err := s.Transaction().List(ctx, filter)

		Expect(err).NotTo(HaveOccurred())
		Expect(drafts).To(ConsistOf(HaveField("AssessmentID", input.AssessmentID), HaveField("AssessmentID", second.AssessmentID)))
	})

	It("inserts multiple vCenters and replaces only the matching staged inventory", func() {
		draft, err := s.Transaction().Create(ctx, input)
		Expect(err).NotTo(HaveOccurred())
		second := inventory
		second.Name = "second vCenter"
		second.VCenterID = "vc-2"
		second.Inventory.VcenterId = second.VCenterID
		Expect(s.Transaction().UpsertInventories(ctx, draft.ID, inventory, second)).To(Succeed())
		before, err := s.Transaction().Get(ctx, draft.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(before.Inventories).To(ConsistOf(HaveField("VCenterID", inventory.VCenterID), HaveField("VCenterID", second.VCenterID)))

		replacement := inventory
		replacement.Name = "replacement"
		replacement.VMsCount = 9
		replacement.Inventory.Vcenter = &model.InventoryData{Vms: model.VMs{Total: 9}}
		Expect(s.Transaction().UpsertInventories(ctx, draft.ID, replacement)).To(Succeed())
		after, err := s.Transaction().Get(ctx, draft.ID)

		Expect(err).NotTo(HaveOccurred())
		Expect(after.Inventories).To(ConsistOf(
			And(
				HaveField("VCenterID", replacement.VCenterID),
				HaveField("Name", replacement.Name),
				HaveField("VMsCount", replacement.VMsCount),
				HaveField("Inventory", replacement.Inventory),
			),
			And(
				HaveField("VCenterID", second.VCenterID),
				HaveField("Name", second.Name),
				HaveField("VMsCount", second.VMsCount),
				HaveField("Inventory", second.Inventory),
			),
		))
	})

	It("deletes only the requested vCenter from the requested draft", func() {
		draft, err := s.Transaction().Create(ctx, input)
		Expect(err).NotTo(HaveOccurred())
		second := inventory
		second.VCenterID = "vc-2"
		second.Inventory.VcenterId = second.VCenterID
		Expect(s.Transaction().UpsertInventories(ctx, draft.ID, inventory, second)).To(Succeed())

		otherInput := input
		otherInput.AssessmentID = uuid.New()
		otherInput.AssessmentName += "-other"
		other, err := s.Transaction().Create(ctx, otherInput)
		Expect(err).NotTo(HaveOccurred())
		otherInventory := inventory
		otherInventory.AssessmentID = other.AssessmentID
		Expect(s.Transaction().UpsertInventories(ctx, other.ID, otherInventory)).To(Succeed())

		Expect(s.Transaction().DeleteInventory(ctx, draft.ID, inventory.VCenterID)).To(Succeed())

		draft, err = s.Transaction().Get(ctx, draft.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(draft.Inventories).To(ConsistOf(HaveField("VCenterID", second.VCenterID)))
		other, err = s.Transaction().Get(ctx, other.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(other.Inventories).To(ConsistOf(HaveField("VCenterID", inventory.VCenterID)))
	})

	It("cascades deletion to the draft's inventories", func() {
		draft, err := s.Transaction().Create(ctx, input)
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Transaction().UpsertInventories(ctx, draft.ID, inventory)).To(Succeed())

		Expect(s.Transaction().Delete(ctx, draft.ID)).To(Succeed())

		_, err = s.Transaction().Get(ctx, draft.ID)
		Expect(err).To(MatchError(store.ErrRecordNotFound))
		var count int64
		Expect(store.FromContext(ctx).Raw(countStagedInventoriesStm, draft.ID).Scan(&count).Error).NotTo(HaveOccurred())
		Expect(count).To(BeZero())
	})

	It("deletes expired drafts and their inventories while keeping active drafts", func() {
		active, err := s.Transaction().Create(ctx, input)
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Transaction().UpsertInventories(ctx, active.ID, inventory)).To(Succeed())

		expiredInput := input
		expiredInput.AssessmentID = uuid.New()
		expiredInput.AssessmentName += "-expired"
		expiredInput.ExpiresAt = time.Now().UTC().Add(-time.Hour)
		expired, err := s.Transaction().Create(ctx, expiredInput)
		Expect(err).NotTo(HaveOccurred())
		expiredInventory := inventory
		expiredInventory.AssessmentID = expired.AssessmentID
		Expect(s.Transaction().UpsertInventories(ctx, expired.ID, expiredInventory)).To(Succeed())

		Expect(s.Transaction().DeleteExpired(ctx)).To(Succeed())

		_, err = s.Transaction().Get(ctx, expired.ID)
		Expect(err).To(MatchError(store.ErrRecordNotFound))
		var count int64
		Expect(store.FromContext(ctx).Raw(countStagedInventoriesStm, expired.ID).Scan(&count).Error).NotTo(HaveOccurred())
		Expect(count).To(BeZero())
		active, err = s.Transaction().Get(ctx, active.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(active.Inventories).To(ConsistOf(HaveField("VCenterID", inventory.VCenterID)))
	})
})
