package duckdb_parser

import (
	"database/sql"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("RVTools shared disk import", func() {
	DescribeTable("infers sharing only when every attachment lacks a sharing mode",
		func(ctx SpecContext, extraHeaders, extraPaths []string, explicitPrivate sql.NullBool) {
			parser, db, cleanup := setupTestParser(GinkgoTB(), &testValidator{})
			DeferCleanup(cleanup)

			vms := []map[string]string{
				{"VM ID": "vm-1", "VM": "one", "VI SDK UUID": "vc-1", "Cluster": "cluster1"},
				{"VM ID": "vm-2", "VM": "two", "VI SDK UUID": "vc-1", "Cluster": "cluster1"},
			}
			headers := []string{
				"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
				"Raw", "Raw LUN ID", "Shared Bus", "Disk Mode", "Thin", "Controller", "Label", "SCSI Unit #",
			}
			disks := []map[string]string{
				{"VM ID": "vm-1", "Path": "[datastore1] shared.vmdk", "Raw": "false"},
				{"VM ID": "vm-2", "Path": "[datastore1] shared.vmdk", "Raw": "false"},
				{"VM ID": "vm-1", "Path": "[datastore1] private.vmdk", "Raw": "false", "Sharing mode": "sharingNone"},
				{"VM ID": "vm-1", "Path": "[datastore1] private.vmdk", "Raw": "false", "Sharing mode": "sharingNone"},
				{"VM ID": "vm-1", "Path": "[datastore1] rdm-a.vmdk", "Raw": "true", "Raw LUN ID": "lun-a"},
				{"VM ID": "vm-2", "Path": "[other] rdm-b.vmdk", "Raw": "true", "Raw LUN ID": "lun-a"},
				{"VM ID": "vm-1", "Path": "[datastore1] raw-without-id.vmdk", "Raw": "true"},
				{"VM ID": "vm-2", "Path": "[datastore1] raw-without-id.vmdk", "Raw": "true"},
				{"VM ID": "vm-1", "Path": "[datastore1] private-rdm-a.vmdk", "Raw": "true", "Raw LUN ID": "lun-b"},
				{"VM ID": "vm-1", "Path": "[datastore1] private-rdm-b.vmdk", "Raw": "true", "Raw LUN ID": "lun-b"},
				{"VM ID": "vm-1", "Path": "[datastore1] reported.vmdk", "Raw": "true", "Sharing mode": "sharingMultiWriter"},
			}
			if len(extraHeaders) > 0 {
				disks = append(disks, map[string]string{"VM ID": "vm-2", "Path": "[datastore1] private.vmdk", "Raw": "false"})
			}
			diskSheet := NewExcelSheet("vDisk", append(headers, extraHeaders...), disks)
			workbook := createTestExcel(GinkgoTB(), append(defaultStandardSheets(vms, nil), diskSheet)...)

			result, err := parser.IngestRvTools(ctx, workbook)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

			rows, err := db.QueryContext(ctx, `SELECT "Path" FROM vdisk WHERE "Sharing mode" IS TRUE`)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(rows.Close)

			var paths []string
			for rows.Next() {
				var path string
				Expect(rows.Scan(&path)).To(Succeed())
				paths = append(paths, path)
			}
			Expect(rows.Err()).NotTo(HaveOccurred())
			sharedPaths := []string{
				"[datastore1] shared.vmdk", "[datastore1] shared.vmdk",
				"[datastore1] rdm-a.vmdk", "[other] rdm-b.vmdk",
			}
			Expect(paths).To(ConsistOf(append(sharedPaths, extraPaths...)))

			var private sql.NullBool
			err = db.QueryRowContext(ctx, `SELECT "Sharing mode" FROM vdisk WHERE "Path" = '[datastore1] private.vmdk' AND "VM ID" = 'vm-1' LIMIT 1`).Scan(&private)
			Expect(err).NotTo(HaveOccurred())
			Expect(private).To(Equal(explicitPrivate))

			var unknownRDMs int
			err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM vdisk
				WHERE "Path" = '[datastore1] raw-without-id.vmdk' AND "Sharing mode" IS NULL`).Scan(&unknownRDMs)
			Expect(err).NotTo(HaveOccurred())
			Expect(unknownRDMs).To(Equal(2))

			count, err := parser.VMsWithSharedDisksCount(ctx, Filters{})
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(2))
		},
		Entry("missing sharing column", nil, nil, sql.NullBool{}),
		Entry("blank values alongside reported flags", []string{"Sharing mode"},
			[]string{"[datastore1] reported.vmdk"}, sql.NullBool{Valid: true}),
	)
})
