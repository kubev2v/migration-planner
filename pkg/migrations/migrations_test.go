package migrations_test

import (
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/kubev2v/migration-planner/internal/config"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/util"
	"github.com/kubev2v/migration-planner/pkg/migrations"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("migrations", Ordered, func() {
	var (
		s      store.Store
		gormdb *gorm.DB
	)

	BeforeAll(func() {
		cfg, err := config.New()
		Expect(err).To(BeNil())
		db, err := store.InitDB(cfg)
		Expect(err).To(BeNil())

		s = store.NewStore(db)
		gormdb = db
	})

	AfterAll(func() {
		_ = s.Close()
	})

	It("backfills OVA downloads from legacy versions and defaults new records to pending", func() {
		tx := gormdb.Begin()
		Expect(tx.Error).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tx.Rollback().Error).NotTo(HaveOccurred()) })
		Expect(tx.Exec("CREATE TEMP TABLE image_infras (source_id TEXT PRIMARY KEY, agent_version TEXT) ON COMMIT DROP").Error).NotTo(HaveOccurred())

		testCases := []struct {
			id         string
			version    *string
			downloaded bool
		}{
			{"missing", nil, false},
			{"empty", util.ToStrPtr(""), false},
			{"blank", util.ToStrPtr("   "), false},
			{"baseline", util.ToStrPtr("v0.5.0"), true},
			{"downloaded", util.ToStrPtr("v0.33.0"), true},
		}
		for _, tc := range testCases {
			Expect(tx.Exec("INSERT INTO image_infras (source_id, agent_version) VALUES (?, ?)", tc.id, tc.version).Error).NotTo(HaveOccurred())
		}

		migration, err := os.ReadFile("sql/20261216120000_add_ova_downloaded_to_image_infras.sql")
		Expect(err).NotTo(HaveOccurred())
		statements := strings.Split(string(migration), "-- +goose Down")
		Expect(statements).To(HaveLen(2))
		Expect(tx.Exec(statements[0]).Error).NotTo(HaveOccurred())
		for _, tc := range testCases {
			var downloaded bool
			Expect(tx.Raw("SELECT ova_downloaded FROM image_infras WHERE source_id = ?", tc.id).Scan(&downloaded).Error).NotTo(HaveOccurred())
			Expect(downloaded).To(Equal(tc.downloaded), tc.id)
		}
		Expect(tx.Exec("INSERT INTO image_infras (source_id) VALUES ('new')").Error).NotTo(HaveOccurred())
		var downloaded bool
		Expect(tx.Raw("SELECT ova_downloaded FROM image_infras WHERE source_id = 'new'").Scan(&downloaded).Error).NotTo(HaveOccurred())
		Expect(downloaded).To(BeFalse())
		Expect(tx.Exec(statements[1]).Error).NotTo(HaveOccurred())
		var columnCount int
		Expect(tx.Raw("SELECT COUNT(*) FROM pg_attribute WHERE attrelid = 'image_infras'::regclass AND attname = 'ova_downloaded' AND NOT attisdropped").Scan(&columnCount).Error).NotTo(HaveOccurred())
		Expect(columnCount).To(BeZero())
	})

	Context("store migrations", Ordered, func() {
		It("fails to migration the db -- migration folder does not exists", func() {
			err := migrations.MigrateStore(gormdb, "some folder")
			Expect(err).NotTo(BeNil())
		})

		It("sucessfully migrate the db", func() {
			currentFolder, err := os.Getwd()
			Expect(err).To(BeNil())

			err = migrations.MigrateStore(gormdb, path.Join(currentFolder, "sql"))
			Expect(err).To(BeNil())

			tableExists := func(name string) bool {
				exists := false
				tx := gormdb.Raw(fmt.Sprintf("SELECT EXISTS (SELECT FROM pg_tables WHERE schemaname = 'public' and tablename = '%s');", name)).Scan(&exists)
				Expect(tx.Error).To(BeNil())

				return exists
			}

			for _, table := range []string{"relations", "agents", "sources", "keys", "image_infras", "assessments", "assessment_cluster_sizing_inputs", "assessment_enhancement_data", "groups", "members", "assessment_inventories"} {
				Expect(tableExists(table)).To(BeTrue())
			}

			// Verify inventories retain their cascading assessment foreign key.
			type FKInfo struct {
				ConstraintName string
				ChildColumn    string
				ParentColumn   string
				DeleteAction   string
			}
			var fkInfo FKInfo
			tx := gormdb.Raw(`
				SELECT
					c.conname AS constraint_name,
					a_child.attname AS child_column,
					a_parent.attname AS parent_column,
					c.confdeltype AS delete_action
				FROM pg_constraint c
				JOIN pg_class child ON child.oid = c.conrelid
				JOIN pg_class parent ON parent.oid = c.confrelid
				JOIN pg_attribute a_child ON a_child.attrelid = c.conrelid AND a_child.attnum = ANY(c.conkey)
				JOIN pg_attribute a_parent ON a_parent.attrelid = c.confrelid AND a_parent.attnum = ANY(c.confkey)
				WHERE c.contype = 'f'
					AND child.relname = 'assessment_inventories'
					AND parent.relname = 'assessments'
				LIMIT 1;
			`).Scan(&fkInfo)
			Expect(tx.Error).To(BeNil())
			Expect(fkInfo.ConstraintName).NotTo(BeEmpty(), "FK constraint should exist")
			Expect(fkInfo.ChildColumn).To(Equal("assessment_id"), "FK should reference assessment_id column")
			Expect(fkInfo.ParentColumn).To(Equal("id"), "FK should reference assessments.id column")
			Expect(fkInfo.DeleteAction).To(Equal("c"), "FK should have ON DELETE CASCADE (confdeltype='c')")
		})

		AfterEach(func() {
			gormdb.Exec("DROP TABLE IF EXISTS assessment_inventories;")
			gormdb.Exec("DROP TABLE IF EXISTS source_subset_inventories;")
			gormdb.Exec("DROP TABLE IF EXISTS assessment_subset_inventories;")
			gormdb.Exec("DROP TABLE IF EXISTS relations;")
			gormdb.Exec("DROP TABLE IF EXISTS snapshots;")
			gormdb.Exec("DROP TABLE IF EXISTS assessment_cluster_sizing_inputs;")
			gormdb.Exec("DROP TABLE IF EXISTS assessment_enhancement_data;")
			gormdb.Exec("DROP TABLE IF EXISTS assessments;")
			gormdb.Exec("DROP TABLE IF EXISTS agents;")
			gormdb.Exec("DROP TABLE IF EXISTS image_infras;")
			gormdb.Exec("DROP TABLE IF EXISTS keys;")
			gormdb.Exec("DROP TABLE IF EXISTS labels;")
			gormdb.Exec("DROP TABLE IF EXISTS sources;")
			gormdb.Exec("DROP TABLE IF EXISTS members;")
			gormdb.Exec("DROP INDEX IF EXISTS idx_partners_customers_partner_id;")
			gormdb.Exec("DROP INDEX IF EXISTS uq_partner_customer_active_username;")
			gormdb.Exec("DROP TABLE IF EXISTS partners_customers;")
			gormdb.Exec("DROP TYPE IF EXISTS request_status;")
			gormdb.Exec("DROP TABLE IF EXISTS groups;")
			gormdb.Exec("DROP TABLE IF EXISTS rvtools_files;")
			gormdb.Exec("DROP TABLE IF EXISTS goose_db_version;")
		})
	})
})
