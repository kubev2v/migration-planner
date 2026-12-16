package duckdb_parser

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQLite nested virtualization ingestion", func() {
	DescribeTable("preserves the Forklift setting", func(source int, expected bool) {
		ctx := context.Background()
		parser, db, cleanup := setupTestParser(GinkgoTB(), nil)
		DeferCleanup(cleanup)

		clusters := []sqliteCluster{{id: "c1", name: "cluster", datacenter: "dc"}}
		vms := []sqliteVM{{id: "vm1", name: "vm", clusterName: "cluster"}}
		path := createTestSQLite(GinkgoTB(), "uuid", clusters, vms)
		_, err := db.ExecContext(ctx, `ATTACH '`+escapeSQLString(path)+`' AS fixture (TYPE sqlite)`)
		Expect(err).NotTo(HaveOccurred())

		_, err = db.ExecContext(ctx, `UPDATE fixture.VM SET NestedHVEnabled = ?`, source)
		Expect(err).NotTo(HaveOccurred())

		_, err = db.ExecContext(ctx, `DETACH fixture`)
		Expect(err).NotTo(HaveOccurred())

		result, err := parser.IngestSqlite(ctx, path)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.HasErrors()).To(BeFalse())

		var stored bool
		err = db.QueryRowContext(ctx, `SELECT nested_hv FROM vinfo WHERE "VM ID" = 'vm1'`).Scan(&stored)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored).To(Equal(expected))
	},
		Entry("enabled", 1, true),
		Entry("disabled", 0, false),
	)
})
