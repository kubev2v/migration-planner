package duckdb_parser

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHosts_MultipathUsesSourceAndHostIdentity(t *testing.T) {
	_, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	_, err := db.Exec(`
		INSERT INTO vhost ("Object ID", "VI SDK UUID", "Host", "Cluster")
		VALUES ('host-1', 'source-a', 'esx-1', 'cluster-a'),
		       ('host-1', 'source-b', 'esx-1', 'cluster-b'),
		       ('host-1', 'source-a', 'esx-1', 'cluster-a');

		INSERT INTO vhostmultipath ("VI SDK UUID", "Host ID", "LUN ID", "Canonical Name",
		       "Logical Unit ID", "Policy", "Path Source", "Paths Reported")
		VALUES ('source-a', 'host-1', 'lun', 'naa.1', 'lun-a', 'VMW_PSP_RR', 'vsphereMultipathInfo', true),
		       ('source-b', 'host-1', 'lun', 'naa.1', 'lun-b', 'FIXED', 'rvtoolsSlots', true),
		       ('unknown', 'host-1', 'lun', 'naa.1', 'lun-unknown', 'FIXED', 'rvtoolsSlots', true);

		INSERT INTO vhostpath ("VI SDK UUID", "Host ID", "LUN ID", "Path ID", "Path Source",
		       "HBA Device", "State", "Is Working Path", "Target Transport")
		VALUES ('source-a', 'host-1', 'lun', 'path-1', 'vsphereMultipathInfo', 'vmhba1', 'active', false,
		       '{"protocol":"iSCSI","addresses":["10.0.0.1"],"portWorldWideName":"000101","vlanId":0}'),
		       ('source-a', 'host-1', 'lun', 'path-2', 'vsphereMultipathInfo', 'vmhba1', 'standby', NULL, NULL),
		       ('source-b', 'host-1', 'lun', 'path-1', 'rvtoolsSlots', 'vmhba1', 'dead', NULL, NULL);

		INSERT INTO vhostnvme ("VI SDK UUID", "Host ID", "Interface Key", "Adapter Key", "Controllers")
		VALUES ('source-a', 'host-1', 'interface', 'adapter', '[{"key":"controller-1","associatedAdapter":"adapter","transportType":"fibreChannel","attachedNamespace":[{"key":"namespace-1","id":7,"blockSize":4096}]},{"key":"controller-2","transportType":"rdma","attachedNamespace":[{"key":"namespace-2","id":7,"blockSize":4096}]}]'),
		       ('source-b', 'host-1', 'interface', 'adapter', NULL)
	`)
	require.NoError(t, err)

	parser := New(db, nil)
	hosts, err := parser.Hosts(context.Background(), Filters{}, Options{})
	require.NoError(t, err)
	require.Len(t, hosts, 3)
	for _, host := range hosts {
		require.Len(t, host.StorageLuns, 1)
		require.Len(t, host.NvmeTopology, 1)
		multipath := host.StorageLuns[0].Multipath
		require.NotNil(t, multipath)
		if host.Cluster == "cluster-b" {
			require.Equal(t, "lun-b", multipath.LogicalUnitID)
			require.Len(t, multipath.Paths, 1)
			require.Equal(t, "dead", multipath.Paths[0].State)
			require.Empty(t, host.NvmeTopology[0].ConnectedControllers)
			continue
		}
		require.Equal(t, "lun-a", multipath.LogicalUnitID)
		require.Len(t, multipath.Paths, 2)
		require.Equal(t, "vmhba1", multipath.Paths[0].AdapterDevice)
		require.Equal(t, "vmhba1", multipath.Paths[1].AdapterDevice)
		require.NotNil(t, multipath.Paths[0].IsWorkingPath)
		require.False(t, *multipath.Paths[0].IsWorkingPath)
		require.Nil(t, multipath.Paths[1].IsWorkingPath)
		require.Equal(t, "000101", multipath.Paths[0].TargetTransport.PortWWN)
		require.NotNil(t, multipath.Paths[0].TargetTransport.VLANID)
		require.Zero(t, *multipath.Paths[0].TargetTransport.VLANID)
		controllers := host.NvmeTopology[0].ConnectedControllers
		require.Len(t, controllers, 2)
		require.Equal(t, "fibreChannel", controllers[0].TransportType)
		require.Equal(t, "rdma", controllers[1].TransportType)
		require.Equal(t, "adapter", controllers[0].AdapterKey)
		require.Len(t, controllers[0].Namespaces, 1)
		require.Len(t, controllers[1].Namespaces, 1)
		require.Equal(t, int32(7), controllers[0].Namespaces[0].ID)
		require.Equal(t, int32(7), controllers[1].Namespaces[0].ID)
	}

	filtered, err := parser.Hosts(context.Background(), Filters{Cluster: "cluster-b"}, Options{Limit: 1})
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	require.Len(t, filtered[0].StorageLuns, 1)
	require.Equal(t, "lun-b", filtered[0].StorageLuns[0].Multipath.LogicalUnitID)

	inv, err := parser.BuildInventory(context.Background(), nil)
	require.NoError(t, err)
	require.NotNil(t, inv.VCenter)
	require.Len(t, inv.VCenter.Infra.Hosts, 3)
	for _, host := range inv.VCenter.Infra.Hosts {
		require.Equal(t, "host-1", host.ID)
		if host.Cluster == "cluster-b" {
			require.Equal(t, "source-b", host.SourceID)
		} else {
			require.Equal(t, "source-a", host.SourceID)
		}
	}
}

func TestBuildInventory_MultipathPreservesAbsentAndEmptyLists(t *testing.T) {
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	_, err := db.Exec(`
		INSERT INTO vhost ("Object ID", "VI SDK UUID", "Host", "Cluster")
		VALUES ('host-1', 'source-a', 'esx-1', 'cluster-a');

		INSERT INTO vhostscsi ("Host ID", "SCSI Disk Key", "Canonical Name", "LUN Vendor", "HBA Device")
		VALUES ('host-1', 'device-scsi', 'naa.known', 'cached vendor', 'vmhba2');

		INSERT INTO vhostmultipath ("VI SDK UUID", "Host ID", "LUN ID", "SCSI Disk Key", "Canonical Name",
		       "Policy", "Path Source", "Paths Reported")
		VALUES ('source-a', 'host-1', 'known', 'device-scsi', 'naa.known', 'FIXED', 'vsphereMultipathInfo', true),
		       ('source-a', 'host-1', 'missing', NULL, 'naa.missing', 'FIXED', 'rvtoolsSlots', false)
	`)
	require.NoError(t, err)

	result, err := parser.BuildInventory(context.Background(), nil)
	require.NoError(t, err)
	require.NotNil(t, result.VCenter)
	require.Len(t, result.VCenter.Infra.Hosts, 1)
	luns := result.VCenter.Infra.Hosts[0].StorageLuns
	require.Len(t, luns, 2)
	require.Equal(t, "naa.known", luns[0].CanonicalName)
	require.Equal(t, "cached vendor", luns[0].Vendor)
	require.Equal(t, []string{"vmhba2"}, luns[0].AdapterDevices)
	require.NotNil(t, luns[0].Multipath)
	require.NotNil(t, luns[0].Multipath.Paths)
	require.Empty(t, luns[0].Multipath.Paths)
	require.Equal(t, "naa.missing", luns[1].CanonicalName)
	require.NotNil(t, luns[1].Multipath)
	require.Nil(t, luns[1].Multipath.Paths)

	require.NoError(t, parser.Cleanup())
	for _, table := range []string{"vhostmultipath", "vhostpath", "vhostnvme"} {
		var count int
		err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&count)
		require.NoError(t, err)
		require.Zero(t, count)
	}
}

func TestHosts_MultipathReadOnlyLegacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.duckdb")
	db := newPreStorageDatabase(t, path)
	require.NoError(t, db.Close())
	legacy, err := sql.Open("duckdb", path+"?access_mode=READ_ONLY")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, legacy.Close()) })

	parser := New(legacy, nil)
	hosts, err := parser.Hosts(context.Background(), Filters{}, Options{})
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.Equal(t, "host-1", hosts[0].Id)
	require.Empty(t, hosts[0].StorageSource)
	require.Empty(t, hosts[0].StorageLuns)
	require.Empty(t, hosts[0].NvmeTopology)
}

func TestIngestSqliteMultipath(t *testing.T) {
	ctx := context.Background()
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	sqlitePath := createTestSQLite(t, "VC-1", []sqliteCluster{
		{id: "cluster-1", name: "cluster1", datacenter: "dc1"},
		{id: "cluster-2", name: "cluster2", datacenter: "dc1"},
	}, []sqliteVM{{id: "vm-1", name: "vm1", clusterName: "cluster1"}})
	_, err := db.Exec(fmt.Sprintf("ATTACH '%s' AS fixture (TYPE sqlite)", escapeSQLString(sqlitePath)))
	require.NoError(t, err)
	_, err = db.Exec(`
		ALTER TABLE fixture.Host ADD COLUMN HostMultipathInfo VARCHAR;
		ALTER TABLE fixture.Host ADD COLUMN HostNvmeTopology VARCHAR;
		UPDATE fixture.Host SET
			HostScsiDisks = '[{"key":"disk-1","canonicalName":"naa.test","uuid":"uuid-a"}]',
			HbaDiskInfo = '[{"key":"hba-1","hbaDevice":"vmhba1"},{"key":"hba-2","hbaDevice":"vmhba2"}]',
			HostMultipathInfo = '[
				{"key":"logical-1","id":"mp-1","lun":"disk-1","policy":"VMW_PSP_FIXED","preferredPath":"p1","storageArrayTypePolicy":"VMW_SATP_ALUA","paths":[
					{"key":"p1","name":"first","lun":"disk-1","adapter":"hba-1","state":"ACTIVE","pathState":"standby","isWorkingPath":false,"transport":{"type":"HostFibreChannelTargetTransport","protocol":"FibreChannel","nodeWorldWideName":"0000000000000001"}},
					{"key":"p1","name":"first","lun":"disk-1","adapter":"hba-1","state":"ACTIVE"},
					{"name":"second","lun":"logical-1","adapter":"hba-1","pathState":"Standby"},
					{"key":"p3","lun":"disk-1","adapter":"hba-2","state":"dead","isWorkingPath":true},
					{"key":"unrelated","lun":"another-disk","adapter":"hba-1","state":"active"}
				]},
				{"key":"logical-2","lun":"disk-2","policy":"VMW_PSP_RR"},
				{"key":"logical-3","lun":"disk-3","paths":[]}
			]',
			HostNvmeTopology = '[
				{"key":"nvme-1","adapter":"hba-nvme","connectedController":[{"key":"ctrl-1","controllerNumber":0,"associatedAdapter":"hba-nvme","transportType":"tcp","attachedNamespace":[{"key":"ns-1","id":1,"name":"namespace","blockSize":512,"capacityInBlocks":0}]}]},
				{"key":"nvme-2","adapter":"hba-2"}
			]'
		WHERE ID = 'host-1';
		UPDATE fixture.Host SET
			HostScsiDisks = '[{"key":"disk-1","canonicalName":"naa.other"}]',
			HbaDiskInfo = '[{"key":"hba-1","hbaDevice":"vmhba9"}]',
			HostMultipathInfo = '[{"key":"logical-1","id":"mp-1","lun":"disk-1","paths":[{"key":"p1","lun":"disk-1","adapter":"hba-1","state":"beforeIO"}]}]'
		WHERE ID = 'host-2';
		DETACH fixture;
	`)
	require.NoError(t, err)

	result, err := parser.IngestSqlite(ctx, sqlitePath)
	require.NoError(t, err)
	require.True(t, result.IsValid(), "%v", result.Errors)

	var owner, canonicalName, lunUUID, logicalUnitKey, logicalUnitID, policy, preferredPath, arrayTypePolicy string
	var reported bool
	err = db.QueryRow(`SELECT "VI SDK UUID", "Canonical Name", "LUN UUID", "Logical Unit Key", "Logical Unit ID", "Policy", "Preferred Path", "Storage Array Type Policy", "Paths Reported"
		FROM vhostmultipath WHERE "Host ID" = 'host-1' AND "SCSI Disk Key" = 'disk-1'`).
		Scan(&owner, &canonicalName, &lunUUID, &logicalUnitKey, &logicalUnitID, &policy, &preferredPath, &arrayTypePolicy, &reported)
	require.NoError(t, err)
	require.Equal(t, []string{"vc-1", "naa.test", "uuid-a", "logical-1", "mp-1", "VMW_PSP_FIXED", "p1", "VMW_SATP_ALUA"},
		[]string{owner, canonicalName, lunUUID, logicalUnitKey, logicalUnitID, policy, preferredPath, arrayTypePolicy})
	require.True(t, reported)

	for _, tc := range []struct {
		key      string
		reported bool
	}{{"logical-2", false}, {"logical-3", true}} {
		err = db.QueryRow(`SELECT "Paths Reported" FROM vhostmultipath WHERE "Host ID" = 'host-1' AND "Logical Unit Key" = ?`, tc.key).Scan(&reported)
		require.NoError(t, err)
		require.Equal(t, tc.reported, reported, tc.key)
	}

	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM vhostpath WHERE "Host ID" = 'host-1'`).Scan(&count))
	require.Equal(t, 3, count)

	var adapter, state, legacyState, systemState, lunRef string
	var working bool
	var target string
	err = db.QueryRow(`SELECT "HBA Device", "State", "Legacy State", "System State", "Path LUN Reference", "Is Working Path", "Target Transport"
		FROM vhostpath WHERE "Host ID" = 'host-1' AND "Path Key" = 'p1'`).
		Scan(&adapter, &state, &legacyState, &systemState, &lunRef, &working, &target)
	require.NoError(t, err)
	require.Equal(t, []string{"vmhba1", "active", "standby", "ACTIVE", "disk-1"}, []string{adapter, state, legacyState, systemState, lunRef})
	require.False(t, working)
	require.JSONEq(t, `{"type":"HostFibreChannelTargetTransport","protocol":"FibreChannel","nodeWorldWideName":"0000000000000001"}`, target)

	var missingWorking sql.NullBool
	err = db.QueryRow(`SELECT "State", "Is Working Path" FROM vhostpath WHERE "Host ID" = 'host-1' AND "Path Name" = 'second'`).
		Scan(&state, &missingWorking)
	require.NoError(t, err)
	require.Equal(t, "standby", state)
	require.False(t, missingWorking.Valid)

	var unknownState sql.NullString
	err = db.QueryRow(`SELECT "HBA Device", "State", "System State" FROM vhostpath WHERE "Host ID" = 'host-2' AND "Path Key" = 'p1'`).
		Scan(&adapter, &unknownState, &systemState)
	require.NoError(t, err)
	require.Equal(t, "vmhba9", adapter)
	require.False(t, unknownState.Valid)
	require.Equal(t, "beforeIO", systemState)

	var controllers sql.NullString
	err = db.QueryRow(`SELECT "Adapter Key", "Controllers" FROM vhostnvme WHERE "Host ID" = 'host-1' AND "Interface Key" = 'nvme-1'`).
		Scan(&adapter, &controllers)
	require.NoError(t, err)
	require.Equal(t, "hba-nvme", adapter)
	require.JSONEq(t, `[{"key":"ctrl-1","controllerNumber":0,"associatedAdapter":"hba-nvme","transportType":"tcp","attachedNamespace":[{"key":"ns-1","id":1,"name":"namespace","blockSize":512,"capacityInBlocks":0}]}]`, controllers.String)
	err = db.QueryRow(`SELECT "Controllers" FROM vhostnvme WHERE "Interface Key" = 'nvme-2'`).Scan(&controllers)
	require.NoError(t, err)
	require.False(t, controllers.Valid)
}

func TestIngestRvToolsMultipath(t *testing.T) {
	ctx := context.Background()
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	_, err := db.ExecContext(ctx, `INSERT INTO vhost ("Host", "Object ID", "VI SDK UUID") VALUES ('same-name', 'other-host', 'other-vc')`)
	require.NoError(t, err)
	for _, entry := range []struct {
		source        string
		multipathRows []map[string]string
	}{
		{
			source: "vc-1",
			multipathRows: []map[string]string{
				{"Host": "Same-Name", "Disk": "naa.disk", "UUID": "lun-uuid", "Policy": "Fixed", "VI SDK UUID": "VC-1",
					"Path 1": "vmhba1", "Path 1 state": "active", "Path 2": "vmhba1", "Path 2 state": "dead", "Path 3 state": "standby"},
				{"Host": "same-name", "Disk": "naa.disk", "UUID": "lun-uuid", "Policy": "Fixed", "VI SDK UUID": "vc-1",
					"Path 1": "vmhba1", "Path 1 state": "dead", "Path 2": "vmhba1", "Path 2 state": "active"},
				{"Host": "same-name", "Disk": "naa.policy-only", "Policy": "VMW_PSP_RR"},
				{"Host": "same-name", "Disk": "naa.conflict", "Policy": "VMW_PSP_RR", "Path 1": "vmhba5", "Path 2": "vmhba6"},
				{"Host": "same-name", "Disk": "naa.conflict", "Policy": "VMW_PSP_RR", "Path 1": "vmhba7"},
				{"Host": "same-name", "Disk": "naa.foreign", "VI SDK UUID": "other-vc", "Path 1": "vmhba8"},
			},
		},
		{
			source: "vc-2",
			multipathRows: []map[string]string{
				{"Host": "same-name", "Disk": "naa.disk", "Policy": "VMW_PSP_MRU", "Path 1": "vmhba2", "Path 1 state": "unknown"},
			},
		},
	} {
		workbook := createTestExcel(t,
			NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
				{"VM ID": entry.source + "-vm", "VM": "vm", "VI SDK UUID": entry.source, "Cluster": "cluster"},
			}),
			NewExcelSheet("vHost", vHostHeaders, []map[string]string{
				{"Host": "same-name", "Object ID": "host-1"},
			}),
			NewExcelSheet("vMultiPath", []string{
				"Host", "Disk", "UUID", "Policy", "VI SDK UUID", "Path 1", "Path 1 state", "Path 2", "Path 2 state", "Path 3 state",
			}, entry.multipathRows),
		)
		result, err := parser.IngestRvTools(ctx, workbook)
		require.NoError(t, err)
		require.True(t, result.IsValid(), "%v", result.Errors)
	}

	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM vhostpath WHERE "VI SDK UUID" = 'vc-1' AND "Host ID" = 'host-1' AND "HBA Device" = 'vmhba1'`).Scan(&count))
	require.Equal(t, 2, count)
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM vhostpath WHERE "VI SDK UUID" = 'vc-2' AND "Host ID" = 'host-1' AND "HBA Device" = 'vmhba2' AND "State" = 'unknown'`).Scan(&count))
	require.Equal(t, 1, count)
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM vhostpath WHERE "Is Working Path" IS NOT NULL OR "Target Transport" IS NOT NULL`).Scan(&count))
	require.Zero(t, count)
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM vhostmultipath WHERE "Canonical Name" = 'naa.foreign'`).Scan(&count))
	require.Zero(t, count)

	for _, name := range []string{"naa.policy-only", "naa.conflict"} {
		var reported bool
		var policy string
		err := db.QueryRow(`SELECT "Paths Reported", "Policy" FROM vhostmultipath WHERE "VI SDK UUID" = 'vc-1' AND "Canonical Name" = ?`, name).
			Scan(&reported, &policy)
		require.NoError(t, err)
		require.False(t, reported)
		require.Equal(t, "VMW_PSP_RR", policy)
	}
}

func TestIngestRvToolsMultipathSurvivesHostMove(t *testing.T) {
	ctx := context.Background()
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	_, err := db.Exec(`INSERT INTO vhostnvme ("VI SDK UUID", "Host ID", "Interface Key")
		VALUES ('vc-1', 'host-1', 'nvme-1')`)
	require.NoError(t, err)

	for _, host := range []struct {
		name       string
		cluster    string
		datacenter string
		disk       string
		device     string
	}{
		{name: "esxi1", cluster: "cluster-a", datacenter: "dc-a", disk: "naa.old", device: "vmhba1"},
		{name: "esxi2", cluster: "cluster-b", datacenter: "dc-b", disk: "naa.new", device: "vmhba2"},
	} {
		workbook := createTestExcel(t,
			NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
				{"VM ID": host.cluster + "-vm", "VM": "vm", "VI SDK UUID": "vc-1", "Cluster": host.cluster},
			}),
			NewExcelSheet("vHost", vHostHeaders, []map[string]string{
				{"Host": host.name, "Object ID": "host-1", "Cluster": host.cluster, "Datacenter": host.datacenter},
			}),
			NewExcelSheet("vMultiPath", []string{"Host", "Disk", "Path 1"}, []map[string]string{
				{"Host": host.name, "Disk": host.disk, "Path 1": host.device},
			}),
		)
		result, err := parser.IngestRvTools(ctx, workbook)
		require.NoError(t, err)
		require.True(t, result.IsValid(), "%v", result.Errors)
	}

	hosts, err := parser.Hosts(ctx, Filters{Cluster: "cluster-b"}, Options{})
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.Equal(t, "host-1", hosts[0].Id)
	require.Equal(t, "vc-1", hosts[0].StorageSource)
	require.Equal(t, "dc-b", hosts[0].Datacenter)
	require.Len(t, hosts[0].StorageLuns, 1)
	require.Equal(t, "naa.new", hosts[0].StorageLuns[0].CanonicalName)
	multipath := hosts[0].StorageLuns[0].Multipath
	require.NotNil(t, multipath)
	require.Len(t, multipath.Paths, 1)
	require.Equal(t, "vmhba2", multipath.Paths[0].AdapterDevice)
	require.Len(t, hosts[0].NvmeTopology, 1)
	require.Equal(t, "nvme-1", hosts[0].NvmeTopology[0].Key)
}

func TestIngestRvToolsMultipathReconcilesDuplicateStates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rows       []map[string]string
		wantStates []string
	}{
		{
			name: "blank state for one of two paths on the same adapter",
			rows: []map[string]string{
				{"Path 1": "vmhba1", "Path 1 state": "active", "Path 2": "vmhba1", "Path 2 state": "dead"},
				{"Path 1": "vmhba1", "Path 1 state": "ACTIVE", "Path 2": "vmhba1"},
			},
			wantStates: []string{"active", "dead"},
		},
		{
			name: "conflicting state leaves the path present",
			rows: []map[string]string{
				{"Path 1": "vmhba1", "Path 1 state": "active", "Path 2": "vmhba2", "Path 2 state": "standby"},
				{"Path 1": "vmhba1", "Path 1 state": "dead", "Path 2": "vmhba2", "Path 2 state": "standby"},
			},
			wantStates: []string{"-", "standby"},
		},
		{
			name: "distinct runtime names can be matched across reordered slots",
			rows: []map[string]string{
				{"Path 1": "vmhba1:C0:T0:L1", "Path 1 state": "active", "Path 2": "vmhba1:C0:T1:L1"},
				{"Path 1": "vmhba1:C0:T1:L1", "Path 1 state": "standby", "Path 2": "vmhba1:C0:T0:L1", "Path 2 state": "ACTIVE"},
			},
			wantStates: []string{"active", "standby"},
		},
		{
			name: "shifted repeated adapter slots leave their states ambiguous",
			rows: []map[string]string{
				{"Path 1": "vmhba1", "Path 1 state": "active", "Path 2": "vmhba1", "Path 2 state": "dead", "Path 3": "vmhba2", "Path 3 state": "standby"},
				{"Path 1": "vmhba2", "Path 1 state": "standby", "Path 2": "vmhba1", "Path 2 state": "active", "Path 3": "vmhba1", "Path 3 state": "dead"},
			},
			wantStates: []string{"-", "-", "standby"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parser, db, cleanup := setupTestParser(t, nil)
			t.Cleanup(cleanup)

			for _, row := range tc.rows {
				row["Host"] = "esxi1"
				row["Disk"] = "naa.test"
			}
			workbook := createTestExcel(t,
				NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
					{"VM ID": "vm-1", "VM": "vm", "VI SDK UUID": "vc-1", "Cluster": "cluster1"},
				}),
				NewExcelSheet("vHost", vHostHeaders, []map[string]string{
					{"Host": "esxi1", "Object ID": "host-1"},
				}),
				NewExcelSheet("vMultiPath", []string{
					"Host", "Disk", "Path 1", "Path 1 state", "Path 2", "Path 2 state", "Path 3", "Path 3 state",
				}, tc.rows),
			)
			result, err := parser.IngestRvTools(context.Background(), workbook)
			require.NoError(t, err)
			require.True(t, result.IsValid(), "%v", result.Errors)

			var count int
			var states sql.NullString
			err = db.QueryRow(`SELECT COUNT(*),
				string_agg(COALESCE("State", '-'), ',' ORDER BY COALESCE("Path Name", "HBA Device"), "Path Slot")
				FROM vhostpath WHERE "LUN ID" = 'disk:naa.test'`).Scan(&count, &states)
			require.NoError(t, err)
			require.Equal(t, len(tc.wantStates), count)
			require.Equal(t, strings.Join(tc.wantStates, ","), states.String)
		})
	}
}

func TestMultipathImportRollsBackIncompleteReplacement(t *testing.T) {
	ctx := context.Background()
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	_, err := db.ExecContext(ctx, `INSERT INTO vhostmultipath ("VI SDK UUID", "Host ID", "LUN ID", "Paths Reported")
		VALUES ('vc-1', 'host-1', 'logical-1', false)`)
	require.NoError(t, err)

	err = parser.executeStatements(ctx, `
		BEGIN TRANSACTION;
		DELETE FROM vhostmultipath WHERE "VI SDK UUID" = 'vc-1';
		INSERT INTO vhostmultipath ("VI SDK UUID", "Host ID", "LUN ID", "Paths Reported")
			VALUES (NULL, 'host-1', 'logical-2', false);
		COMMIT;
	`)
	require.ErrorContains(t, err, "NOT NULL")

	var lunID string
	require.NoError(t, db.QueryRow(`SELECT "LUN ID" FROM vhostmultipath WHERE "VI SDK UUID" = 'vc-1'`).Scan(&lunID))
	require.Equal(t, "logical-1", lunID)
	require.NoError(t, parser.executeStatements(ctx, "BEGIN TRANSACTION; COMMIT;"))
}

func TestIngestSqliteMultipathReplacesSourceWithoutHosts(t *testing.T) {
	ctx := context.Background()
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	for _, source := range []string{"vc-1", "vc-2"} {
		_, err := db.Exec(`INSERT INTO vhostmultipath ("VI SDK UUID", "Host ID", "LUN ID", "Paths Reported")
			VALUES (?, 'host-1', 'lun-1', true)`, source)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO vhostpath ("VI SDK UUID", "Host ID", "LUN ID", "Path ID", "Path Source")
			VALUES (?, 'host-1', 'lun-1', 'path-1', 'vsphereMultipathInfo')`, source)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO vhostnvme ("VI SDK UUID", "Host ID", "Interface Key")
			VALUES (?, 'host-1', 'nvme-1')`, source)
		require.NoError(t, err)
	}

	path := createTestSQLite(t, "VC-1", nil, nil)
	_, err := parser.IngestSqlite(ctx, path)
	require.NoError(t, err)

	var lunOwner, pathOwner, nvmeOwner string
	err = db.QueryRow(`SELECT (SELECT "VI SDK UUID" FROM vhostmultipath),
		(SELECT "VI SDK UUID" FROM vhostpath), (SELECT "VI SDK UUID" FROM vhostnvme)`).
		Scan(&lunOwner, &pathOwner, &nvmeOwner)
	require.NoError(t, err)
	require.Equal(t, []string{"vc-2", "vc-2", "vc-2"}, []string{lunOwner, pathOwner, nvmeOwner})
}

func TestIngestSqliteMultipathAcceptsLegacyHostColumns(t *testing.T) {
	ctx := context.Background()
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	path := createTestSQLite(t, "VC-1",
		[]sqliteCluster{{id: "cluster-1", name: "cluster1", datacenter: "dc1"}},
		[]sqliteVM{{id: "vm-1", name: "vm1", clusterName: "cluster1"}},
	)
	_, err := db.Exec(fmt.Sprintf("ATTACH '%s' AS fixture (TYPE sqlite)", escapeSQLString(path)))
	require.NoError(t, err)
	_, err = db.Exec(`
		ALTER TABLE fixture.Host DROP COLUMN HostScsiDisks;
		ALTER TABLE fixture.Host DROP COLUMN HbaDiskInfo;
		DETACH fixture;
	`)
	require.NoError(t, err)

	result, err := parser.IngestSqlite(ctx, path)
	require.NoError(t, err)
	require.True(t, result.IsValid(), "%v", result.Errors)

	var luns, paths, nvme int
	err = db.QueryRow(`SELECT (SELECT count(*) FROM vhostmultipath),
		(SELECT count(*) FROM vhostpath), (SELECT count(*) FROM vhostnvme)`).Scan(&luns, &paths, &nvme)
	require.NoError(t, err)
	require.Equal(t, []int{0, 0, 0}, []int{luns, paths, nvme})
}

func TestIngestRvToolsMultipathPreservesUnreportedHosts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		hasMultipath bool
		updatedLun   string
		updatedPath  string
	}{
		{name: "partial multipath sheet", hasMultipath: true, updatedLun: "disk:naa.updated", updatedPath: "slot:1"},
		{name: "missing multipath sheet", updatedLun: "lun-1", updatedPath: "path-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			parser, db, cleanup := setupTestParser(t, nil)
			t.Cleanup(cleanup)

			_, err := db.Exec(`
				INSERT INTO vhostmultipath ("VI SDK UUID", "Host ID", "LUN ID", "Paths Reported")
				SELECT source_id, host_id, 'lun-1', true
				FROM (VALUES ('vc-1', 'host-1'), ('vc-1', 'host-2'), ('vc-2', 'host-1')) AS owners(source_id, host_id);
				INSERT INTO vhostpath ("VI SDK UUID", "Host ID", "LUN ID", "Path ID", "Path Source")
				SELECT "VI SDK UUID", "Host ID", "LUN ID", 'path-1', 'vsphereMultipathInfo' FROM vhostmultipath;
				INSERT INTO vhostnvme ("VI SDK UUID", "Host ID", "Interface Key")
				SELECT "VI SDK UUID", "Host ID", 'nvme-1' FROM vhostmultipath
			`)
			require.NoError(t, err)

			sheets := []ExcelSheet{
				NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
					{"VM ID": "vm-1", "VM": "vm1", "VI SDK UUID": "VC-1", "Cluster": "cluster1"},
				}),
				NewExcelSheet("vHost", vHostHeaders, []map[string]string{
					{"Host": "esxi1", "Object ID": "host-1"}, {"Host": "esxi2", "Object ID": "host-2"},
				}),
			}
			if tc.hasMultipath {
				sheets = append(sheets, NewExcelSheet("vMultiPath", []string{"Host", "Disk", "Path 1"}, []map[string]string{
					{"Host": "esxi1", "Disk": "naa.updated", "Path 1": "vmhba1"},
				}))
			}
			workbook := createTestExcel(t, sheets...)
			result, err := parser.IngestRvTools(ctx, workbook)
			require.NoError(t, err)
			require.True(t, result.IsValid(), "%v", result.Errors)

			var luns, paths, nvmeOwners string
			err = db.QueryRow(`SELECT
				(SELECT string_agg("LUN ID", ',' ORDER BY "VI SDK UUID", "Host ID") FROM vhostmultipath),
				(SELECT string_agg("Path ID", ',' ORDER BY "VI SDK UUID", "Host ID") FROM vhostpath),
				(SELECT string_agg("VI SDK UUID" || '/' || "Host ID", ',' ORDER BY "VI SDK UUID", "Host ID") FROM vhostnvme)`).
				Scan(&luns, &paths, &nvmeOwners)
			require.NoError(t, err)
			require.Equal(t, tc.updatedLun+",lun-1,lun-1", luns)
			require.Equal(t, tc.updatedPath+",path-1,path-1", paths)
			require.Equal(t, "vc-1/host-1,vc-1/host-2,vc-2/host-1", nvmeOwners)
		})
	}
}

func TestIngestRvToolsMultipathWorkbookSourceUUID(t *testing.T) {
	const currentUUID = "11AAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"
	const legacyUUID = "22AAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"
	for _, tc := range []struct {
		name    string
		sdkUUID string
		want    string
	}{
		{name: "placeholder falls back to legacy UUID", sdkUUID: " vM ", want: legacyUUID},
		{name: "valid SDK UUID takes precedence", sdkUUID: currentUUID, want: currentUUID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			parser, _, cleanup := setupTestParser(t, nil)
			t.Cleanup(cleanup)

			workbook := createTestExcel(t,
				NewExcelSheet("vInfo", append(append([]string(nil), vInfoHeaders...), "vCenter UUID"), []map[string]string{
					{"VM ID": "vm-1", "VM": "vm", "VI SDK UUID": tc.sdkUUID, "vCenter UUID": legacyUUID, "Cluster": "cluster-1"},
				}),
				NewExcelSheet("vHost", vHostHeaders, []map[string]string{
					{"Host": "esxi1", "Object ID": "host-1", "Cluster": "cluster-1"},
				}),
				NewExcelSheet("vMultiPath", []string{"Host", "Disk", "Policy", "Path 1"}, []map[string]string{
					{"Host": "esxi1", "Disk": "naa.1", "Policy": "VMW_PSP_RR", "Path 1": "vmhba1"},
				}),
			)
			result, err := parser.IngestRvTools(ctx, workbook)
			require.NoError(t, err)
			require.True(t, result.IsValid(), "%v", result.Errors)

			inv, err := parser.BuildInventory(ctx, nil)
			require.NoError(t, err)
			require.NotNil(t, inv.VCenter)
			require.Len(t, inv.VCenter.Infra.Hosts, 1)
			host := inv.VCenter.Infra.Hosts[0]
			require.Equal(t, strings.ToLower(tc.want), host.SourceID)
			require.Len(t, host.StorageLuns, 1)
			multipath := host.StorageLuns[0].Multipath
			require.NotNil(t, multipath)
			require.Equal(t, "VMW_PSP_RR", multipath.Policy)
			require.Len(t, multipath.Paths, 1)
			require.Equal(t, "vmhba1", multipath.Paths[0].AdapterDevice)
			require.Equal(t, tc.want, inv.VCenterID)
		})
	}
}

func TestIngestRvToolsMultipathPrefersExplicitHostSource(t *testing.T) {
	ctx := context.Background()
	parser, db, cleanup := setupTestParser(t, nil)
	t.Cleanup(cleanup)

	_, err := db.Exec(`INSERT INTO vhostmultipath ("VI SDK UUID", "Host ID", "LUN ID", "Policy", "Paths Reported")
		VALUES ('vm-source', 'previous-host', 'previous-lun', 'previous-policy', false)`)
	require.NoError(t, err)
	workbook := createTestExcel(t,
		NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
			{"VM ID": "vm-1", "VM": "vm", "VI SDK UUID": "vm-source", "Cluster": "cluster"},
		}),
		NewExcelSheet("vHost", append(append([]string(nil), vHostHeaders...), "VI SDK UUID"), []map[string]string{
			{"Host": "known-host", "Object ID": "host-1", "VI SDK UUID": "host-source"},
			{"Host": "unknown-host", "Object ID": "host-2"},
		}),
		NewExcelSheet("vMultiPath", []string{"Host", "Disk", "VI SDK UUID", "Path 1"}, []map[string]string{
			{"Host": "known-host", "Disk": "naa.1", "VI SDK UUID": "host-source", "Path 1": "vmhba1"},
			{"Host": "unknown-host", "Disk": "naa.2", "VI SDK UUID": "vm-source", "Path 1": "vmhba2"},
		}),
	)
	result, err := parser.IngestRvTools(ctx, workbook)
	require.NoError(t, err)
	require.True(t, result.IsValid(), "%v", result.Errors)

	var count int
	err = db.QueryRow(`SELECT count(*) FROM vhostpath WHERE "VI SDK UUID" = 'host-source' AND "Host ID" = 'host-1'`).Scan(&count)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	err = db.QueryRow(`SELECT count(*) FROM vhostpath WHERE "Host ID" = 'host-2'`).Scan(&count)
	require.NoError(t, err)
	require.Zero(t, count)
	err = db.QueryRow(`SELECT count(*) FROM vhostmultipath WHERE "VI SDK UUID" = 'vm-source' AND "Policy" = 'previous-policy'`).Scan(&count)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}
