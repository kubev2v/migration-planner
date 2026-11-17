package duckdb_parser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kubev2v/migration-planner/pkg/store"
)

func TestGuestDiskProjection(t *testing.T) {
	p, db, cleanup := setupTestParser(t, nil)
	defer cleanup()
	_, err := db.Exec(`INSERT INTO vinfo ("VM ID","VM") VALUES ('vm-1','one'),('vm-2','two'); INSERT INTO vpartition VALUES ('vm-1','/','ext4',100,40),('vm-1','/data',NULL,NULL,0)`)
	require.NoError(t, err)
	vms, err := p.VMs(context.Background(), Filters{VmId: "vm-1"}, Options{})
	require.NoError(t, err)
	require.Len(t, vms, 1)
	require.Len(t, vms[0].GuestDisks, 2)
	require.EqualValues(t, 60, *vms[0].GuestDisks[0].UsedSpace)
	require.Nil(t, vms[0].GuestDisks[1].UsedSpace)
	require.NotNil(t, vms[0].GuestDisks[1].FreeSpace)
	require.Zero(t, *vms[0].GuestDisks[1].FreeSpace)
	require.NoError(t, p.Cleanup())
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM vpartition`).Scan(&count))
	require.Zero(t, count)
}

func TestGuestDiskIngestion(t *testing.T) {
	for _, source := range []string{"sqlite", "rvtools"} {
		for _, present := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/present=%v", source, present), func(t *testing.T) {
				p, db, cleanup := setupTestParser(t, nil)
				defer cleanup()
				var result ValidationResult
				var err error
				if source == "sqlite" {
					path := createTestSQLite(t, "vc", []sqliteCluster{{id: "c-1", name: "cluster", datacenter: "dc"}}, []sqliteVM{{id: "vm-1", name: "one", clusterName: "cluster"}})
					if present {
						_, err = db.Exec(fmt.Sprintf(`ATTACH '%s' AS fixture (TYPE sqlite); ALTER TABLE fixture.VM ADD COLUMN GuestDisks VARCHAR; UPDATE fixture.VM SET GuestDisks='[{"diskPath":"/","capacity":104857600,"freeSpace":41943040,"filesystemType":"ext4"},{"diskPath":"/data","freeSpace":0},{"diskPath":""}]'; DETACH fixture`, escapeSQLString(path)))
						require.NoError(t, err)
					}
					result, err = p.IngestSqlite(context.Background(), path)
				} else {
					sheets := defaultStandardSheets([]map[string]string{{"VM ID": "vm-1", "VM": "one", "Template": "false", "Cluster": "cluster", "VI SDK UUID": "vc"}}, nil)
					if present {
						sheets = append(sheets, NewExcelSheet("vPartition", []string{"VM", "Disk", "Capacity MiB", "Free MiB"}, []map[string]string{{"VM": "one", "Disk": "/", "Capacity MiB": "100", "Free MiB": "40"}, {"VM": "one", "Disk": "/data", "Capacity MiB": "bad", "Free MiB": "0"}}))
					}
					result, err = p.IngestRvTools(context.Background(), createTestExcel(t, sheets...))
				}
				require.NoError(t, err)
				require.True(t, result.IsValid(), "%v", result.Errors)
				vms, err := p.VMs(context.Background(), Filters{VmId: "vm-1"}, Options{})
				require.NoError(t, err)
				require.Len(t, vms, 1)
				if present {
					require.Len(t, vms[0].GuestDisks, 2)
					require.EqualValues(t, 100, *vms[0].GuestDisks[0].Capacity)
					require.EqualValues(t, 60, *vms[0].GuestDisks[0].UsedSpace)
					require.Nil(t, vms[0].GuestDisks[1].Capacity)
					require.Nil(t, vms[0].GuestDisks[1].UsedSpace)
					require.Zero(t, *vms[0].GuestDisks[1].FreeSpace)
					if source == "rvtools" {
						require.Empty(t, vms[0].GuestDisks[0].FilesystemType)
					}
				} else {
					require.Empty(t, vms[0].GuestDisks)
				}
				require.NoError(t, p.Cleanup())
				var count int
				require.NoError(t, db.QueryRow(`SELECT count(*) FROM vpartition`).Scan(&count))
				require.Zero(t, count)
				// Reusing this parser for a later source must not retain guest rows.
				sheets := defaultStandardSheets([]map[string]string{{"VM ID": "vm-next", "VM": "next", "Template": "false", "Cluster": "cluster", "VI SDK UUID": "vc"}}, nil)
				_, err = p.IngestRvTools(context.Background(), createTestExcel(t, sheets...))
				require.NoError(t, err)
				next, err := p.VMs(context.Background(), Filters{}, Options{})
				require.NoError(t, err)
				require.Len(t, next, 1)
				require.Empty(t, next[0].GuestDisks)
			})
		}
	}
}

func TestGuestDiskLegacyReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	p := New(db, nil)
	require.NoError(t, p.Init())
	_, err = db.Exec(`DROP TABLE vpartition; INSERT INTO vinfo ("VM ID","VM") VALUES ('vm-1','old')`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	db, err = sql.Open("duckdb", path+"?access_mode=READ_ONLY")
	require.NoError(t, err)
	p = New(db, nil)
	for range 2 {
		vms, err := p.VMs(context.Background(), Filters{}, Options{})
		require.NoError(t, err)
		require.Len(t, vms, 1)
		require.Empty(t, vms[0].GuestDisks)
	}
	require.NoError(t, db.Close())
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestGuestDiskRVToolsOwnership(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fields   map[string]string
		wantVMID string
	}{
		{"name resolved by location", map[string]string{"Cluster": "a", "Host": "esxi-a"}, "vm-1"},
		{"ambiguous name", nil, ""},
		{"unmatched id does not fall back to name", map[string]string{"VM ID": "missing", "Cluster": "a"}, ""},
		{"explicit id takes precedence over location", map[string]string{"VM ID": "vm-1", "Datacenter": "old-dc", "Cluster": "old-cluster", "Host": "old-host"}, "vm-1"},
		{"name resolved by current vCenter UUID", map[string]string{"VI SDK UUID": "vc-b"}, "vm-2"},
		{"name resolved by legacy vCenter UUID", map[string]string{"vCenter UUID": " vc-b "}, "vm-2"},
		{"placeholder current UUID falls back to legacy UUID", map[string]string{"VI SDK UUID": "VM", "vCenter UUID": "vc-b"}, "vm-2"},
		{"placeholder UUIDs do not block id matching", map[string]string{"VM ID": "vm-1", "VI SDK UUID": "VM", "vCenter UUID": "VM"}, "vm-1"},
		{"explicit id from the wrong legacy vCenter is rejected", map[string]string{"VM ID": "vm-1", "vCenter UUID": "vc-b"}, ""},
		{"current vCenter UUID takes precedence over legacy", map[string]string{"VM ID": "vm-1", "VI SDK UUID": "vc-a", "vCenter UUID": "vc-b"}, "vm-1"},
		{"missing owner", map[string]string{"VM": "missing"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, cleanup := setupTestParser(t, nil)
			t.Cleanup(cleanup)
			sheets := defaultStandardSheets([]map[string]string{
				{"VM ID": "vm-1", "VM": "same", "Datacenter": "dc-a", "Cluster": "a", "Host": "esxi-a", "Template": "false", "VI SDK UUID": "vc-a"},
				{"VM ID": "vm-2", "VM": "same", "Datacenter": "dc-b", "Cluster": "b", "Host": "esxi-b", "Template": "false", "VI SDK UUID": "vc-b"},
			}, nil)
			row := map[string]string{"VM": "same", "Disk": "/", "Capacity MiB": "0", "Free MiB": "0"}
			for key, value := range tc.fields {
				row[key] = value
			}
			headers := []string{"VM ID", "VM", "Datacenter", "Cluster", "Host", "VI SDK UUID", "vCenter UUID", "Disk", "Capacity MiB", "Free MiB"}
			sheets = append(sheets, NewExcelSheet("vPartition", headers, []map[string]string{row}))
			ctx := context.Background()
			result, err := p.IngestRvTools(ctx, createTestExcel(t, sheets...))
			require.NoError(t, err)
			require.True(t, result.IsValid(), "%v", result.Errors)

			vms, err := p.VMs(ctx, Filters{}, Options{})
			require.NoError(t, err)
			require.Len(t, vms, 2)
			var owners []string
			for _, vm := range vms {
				for _, disk := range vm.GuestDisks {
					require.Equal(t, "/", disk.DiskPath)
					owners = append(owners, vm.ID)
				}
			}
			if tc.wantVMID == "" {
				require.Empty(t, owners)
			} else {
				require.Equal(t, []string{tc.wantVMID}, owners)
			}
		})
	}
}

func TestGuestDiskSQLiteKeepsValidVMsWhenAnotherHasInvalidJSON(t *testing.T) {
	for _, invalid := range []struct {
		name string
		json string
	}{
		{"malformed JSON", `[{"diskPath":`},
		{"JSON object instead of an array", `{"diskPath":"/wrong"}`},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			ctx := context.Background()
			p, db, cleanup := setupTestParser(t, nil)
			t.Cleanup(cleanup)
			path := createTestSQLite(t, "vc", []sqliteCluster{{id: "c-1", name: "cluster", datacenter: "dc"}}, []sqliteVM{
				{id: "vm-valid", name: "valid", clusterName: "cluster"},
				{id: "vm-invalid", name: "invalid", clusterName: "cluster"},
			})
			_, err := db.ExecContext(ctx, fmt.Sprintf("ATTACH '%s' AS fixture (TYPE sqlite)", escapeSQLString(path)))
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "ALTER TABLE fixture.VM ADD COLUMN GuestDisks VARCHAR")
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "UPDATE fixture.VM SET GuestDisks = ? WHERE ID = 'vm-valid'", `[{"diskPath":"/data","capacity":104857600,"freeSpace":0}]`)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "UPDATE fixture.VM SET GuestDisks = ? WHERE ID = 'vm-invalid'", invalid.json)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "DETACH fixture")
			require.NoError(t, err)

			result, err := p.IngestSqlite(ctx, path)
			require.NoError(t, err)
			require.True(t, result.IsValid(), "%v", result.Errors)
			vms, err := p.VMs(ctx, Filters{VmId: "vm-valid"}, Options{})
			require.NoError(t, err)
			require.Len(t, vms, 1)
			require.Len(t, vms[0].GuestDisks, 1)
			disk := vms[0].GuestDisks[0]
			require.Equal(t, "/data", disk.DiskPath)
			require.NotNil(t, disk.Capacity)
			require.EqualValues(t, 100, *disk.Capacity)
			require.NotNil(t, disk.FreeSpace)
			require.Zero(t, *disk.FreeSpace)

			vms, err = p.VMs(ctx, Filters{VmId: "vm-invalid"}, Options{})
			require.NoError(t, err)
			require.Len(t, vms, 1)
			require.Empty(t, vms[0].GuestDisks)
		})
	}
}

type guestSchemaCounter struct {
	store.QueryInterceptor
	calls int
	fail  bool
}

func (c *guestSchemaCounter) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if strings.Contains(q, "table_name, column_name FROM information_schema.columns") {
		c.calls++
		if c.fail {
			return nil, errors.New("schema lookup unavailable")
		}
	}
	return c.QueryInterceptor.QueryContext(ctx, q, args...)
}

func TestGuestDiskCapabilityCache(t *testing.T) {
	_, db, cleanup := setupTestParser(t, nil)
	defer cleanup()
	_, err := db.Exec(`DROP TABLE vpartition; INSERT INTO vinfo ("VM ID","VM") VALUES ('vm-1','old')`)
	require.NoError(t, err)
	counter := &guestSchemaCounter{QueryInterceptor: db, fail: true}
	p := New(counter, nil)
	_, err = p.VMs(context.Background(), Filters{}, Options{})
	require.ErrorContains(t, err, "schema lookup unavailable")
	counter.fail = false
	for range 2 {
		vms, err := p.VMs(context.Background(), Filters{}, Options{})
		require.NoError(t, err)
		require.Empty(t, vms[0].GuestDisks)
	}
	require.Equal(t, 2, counter.calls, "failed schema lookups must be retried, successful ones cached")
	require.NoError(t, p.Init())
	_, err = db.Exec(`INSERT INTO vpartition VALUES ('vm-1','/',NULL,10,0)`)
	require.NoError(t, err)
	vms, err := p.VMs(context.Background(), Filters{}, Options{})
	require.NoError(t, err)
	require.Len(t, vms[0].GuestDisks, 1)
	require.Equal(t, 3, counter.calls, "Init must refresh the schema capability")
	_, err = New(counter, nil).VMs(context.Background(), Filters{}, Options{})
	require.NoError(t, err)
	require.Equal(t, 4, counter.calls, "each parser resolves its own schema")
}
