package duckdb_parser

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	_ "github.com/marcboeker/go-duckdb/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"github.com/kubev2v/migration-planner/pkg/duckdb_parser/models"
	"github.com/kubev2v/migration-planner/pkg/inventory"
	"github.com/kubev2v/migration-planner/pkg/store"
)

// testValidator returns no concerns for all VMs.
type testValidator struct{}

func (v *testValidator) Validate(ctx context.Context, vm models.VM) ([]models.Concern, error) {
	return nil, nil
}

// testWarningValidator returns warnings for all VMs.
type testWarningValidator struct{}

func (v *testWarningValidator) Validate(ctx context.Context, vm models.VM) ([]models.Concern, error) {
	return []models.Concern{
		{
			Id:         "test.warning",
			Label:      "Test Warning",
			Category:   "Warning",
			Assessment: "This is a test warning for testing purposes.",
		},
	}, nil
}

// testMultiCategoryValidator returns concerns of multiple categories per VM.
// vm-001 gets Critical + Warning, vm-002 gets Warning + Information.
type testMultiCategoryValidator struct{}

func (v *testMultiCategoryValidator) Validate(ctx context.Context, vm models.VM) ([]models.Concern, error) {
	if vm.ID == "vm-001" {
		return []models.Concern{
			{Id: "critical.1", Label: "Critical issue", Category: "Critical", Assessment: "Critical."},
			{Id: "warning.1", Label: "Warning issue", Category: "Warning", Assessment: "Warning."},
		}, nil
	}
	if vm.ID == "vm-002" {
		return []models.Concern{
			{Id: "warning.2", Label: "Another warning", Category: "Warning", Assessment: "Warning."},
			{Id: "info.1", Label: "Info issue", Category: "Information", Assessment: "Info."},
		}, nil
	}
	return nil, nil
}

// testCriticalValidator returns critical concerns for all VMs.
type testCriticalValidator struct{}

func (v *testCriticalValidator) Validate(ctx context.Context, vm models.VM) ([]models.Concern, error) {
	return []models.Concern{
		{
			Id:         "test.critical",
			Label:      "Test Critical",
			Category:   "Critical",
			Assessment: "This is a critical issue.",
		},
	}, nil
}

// setupTestParser creates a new in-memory DuckDB parser with the test validator.
func setupTestParser(t testing.TB, validator Validator) (*Parser, *sql.DB, func()) {
	t.Helper()
	db, err := sql.Open("duckdb", "")
	require.NoError(t, err)

	parser := New(db, validator)
	require.NoError(t, parser.Init())
	// SQLite callers provide the category lookup table, even when no names are available.
	_, err = db.Exec(`CREATE TABLE tag_categories (id VARCHAR, name VARCHAR)`)
	require.NoError(t, err)

	cleanup := func() {
		_ = db.Close()
	}
	return parser, db, cleanup
}

// ExcelSheet defines a sheet (name, headers, rows) for createTestExcel.
// Row maps are keyed by header name; only provided keys are written.
type ExcelSheet struct {
	Name    string
	Headers []string
	Rows    []map[string]string
}

// NewExcelSheet builds a sheet value for createTestExcel.
func NewExcelSheet(name string, headers []string, rows []map[string]string) ExcelSheet {
	return ExcelSheet{Name: name, Headers: headers, Rows: rows}
}

// Standard sheet header sets for ingestion template compatibility.
var (
	vInfoHeaders = []string{
		"VM", "VM ID", "VI SDK UUID", "VI SDK API Version", "Host", "CPUs", "Memory", "Powerstate",
		"Cluster", "Datacenter", "Template", "CBT", "Firmware", "Connection state",
		"FT State", "EnableUUID", "Folder", "DNS Name", "Primary IP Address",
		"In Use MiB", "HW version", "Provisioned MiB", "Resource pool",
		"OS according to the configuration file", "OS according to the VMware Tools",
		"VM UUID", "Total disk capacity MiB", "migration_excluded",
	}
	vHostHeaders      = []string{"Datacenter", "Cluster", "# Cores", "# CPU", "Object ID", "# Memory", "Model", "Vendor", "Host", "Config status", "VMotion support", "Storage VMotion support"}
	vDatastoreHeaders = []string{"Hosts", "Address", "Name", "Object ID", "Free MiB", "MHA", "Capacity MiB", "Type",
		"SIOC Enabled", "SIOC Congestion Threshold", "SIOC Congestion Threshold Mode", "SIOC Percent Of Peak Throughput", "VI SDK UUID"}
	vClusterHeaders = []string{"Name", "Object ID", "DRS enabled", "DRS default VM behavior", "HA enabled", "VI SDK UUID"}
)

// defaultStandardSheets returns vInfo, vHost, default vDatastore, and vCluster from hosts for createTestExcel.
func defaultStandardSheets(vms, hosts []map[string]string) []ExcelSheet {
	clustersSeen := make(map[string]bool)
	var vClustersRows []map[string]string
	for i, host := range hosts {
		cluster, ok := host["Cluster"]
		if !ok || clustersSeen[cluster] {
			continue
		}
		clustersSeen[cluster] = true
		vClustersRows = append(vClustersRows, map[string]string{"Name": cluster, "Object ID": fmt.Sprintf("domain-c%d", i+1), "DRS enabled": "false", "HA enabled": ""})
	}

	vDatastoreRows := []map[string]string{
		{
			"Hosts":                           "esxi-host-1",
			"Address":                         "10.0.0.1",
			"Name":                            "datastore1",
			"Object ID":                       "datastore-001",
			"Free MiB":                        "524288",
			"MHA":                             "false",
			"Capacity MiB":                    "1048576",
			"Type":                            "VMFS",
			"SIOC Enabled":                    "false",
			"SIOC Congestion Threshold":       "30",
			"SIOC Congestion Threshold Mode":  "automatic",
			"SIOC Percent Of Peak Throughput": "90",
		},
	}

	return []ExcelSheet{
		NewExcelSheet("vInfo", vInfoHeaders, vms),
		NewExcelSheet("vHost", vHostHeaders, hosts),
		NewExcelSheet("vDatastore", vDatastoreHeaders, vDatastoreRows),
		NewExcelSheet("vCluster", vClusterHeaders, vClustersRows),
	}
}

// createTestExcel generates a test Excel file from variadic sheets (vInfo, vHost, vDisk, etc.).
// Nothing is mandatory; pass only the sheets you need. Use NewExcelSheet(name, headers, rows).
func createTestExcel(t testing.TB, sheets ...ExcelSheet) string {
	t.Helper()

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	firstSheet := true
	for _, sh := range sheets {
		idx, err := f.NewSheet(sh.Name)
		require.NoError(t, err)
		if firstSheet {
			f.SetActiveSheet(idx)
			firstSheet = false
		}
		for i, h := range sh.Headers {
			cellRef := fmt.Sprintf("%s1", columnLetter(i))
			require.NoError(t, f.SetCellValue(sh.Name, cellRef, h))
		}
		for rowIdx, row := range sh.Rows {
			r := rowIdx + 2
			for colIdx, header := range sh.Headers {
				cellRef := fmt.Sprintf("%s%d", columnLetter(colIdx), r)
				if val, ok := row[header]; ok {
					require.NoError(t, f.SetCellValue(sh.Name, cellRef, val))
				}
			}
		}
	}

	_ = f.DeleteSheet("Sheet1")

	// Write to temp file inside t.TempDir() so cleanup is automatic
	tmpPath := filepath.Join(t.TempDir(), "test-rvtools.xlsx")
	require.NoError(t, f.SaveAs(tmpPath))

	return tmpPath
}

// createTestExcelWithCustomHeaders generates a test Excel file with a custom vInfo header set.
// Used to test scenarios where required columns (e.g. "VM ID") are missing from the sheet.
func createTestExcelWithCustomHeaders(t *testing.T, vInfoHeaders []string, vms []map[string]string) string {
	t.Helper()

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	vInfoIndex, err := f.NewSheet("vInfo")
	require.NoError(t, err)
	f.SetActiveSheet(vInfoIndex)

	for i, h := range vInfoHeaders {
		cellRef := fmt.Sprintf("%s1", columnLetter(i))
		require.NoError(t, f.SetCellValue("vInfo", cellRef, h))
	}
	for rowIdx, vm := range vms {
		row := rowIdx + 2
		for colIdx, header := range vInfoHeaders {
			cellRef := fmt.Sprintf("%s%d", columnLetter(colIdx), row)
			if val, ok := vm[header]; ok {
				require.NoError(t, f.SetCellValue("vInfo", cellRef, val))
			}
		}
	}

	_ = f.DeleteSheet("Sheet1")

	// Write to temp file inside t.TempDir() so cleanup is automatic
	tmpPath := filepath.Join(t.TempDir(), "test-rvtools.xlsx")
	require.NoError(t, f.SaveAs(tmpPath))

	return tmpPath
}

func columnLetter(col int) string {
	name, _ := excelize.ColumnNumberToName(col + 1)
	return name
}

func TestBuildInventory_BasicStructure(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOff", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Verify basic structure
	require.NotNil(t, inv)
	require.NotNil(t, inv.VCenter, "VCenter data should be populated")
	require.NotEmpty(t, inv.Clusters, "Clusters should be populated")
}

func TestBuildInventory_VMCounts(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOff", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// VCenter total should equal sum of VMs
	assert.Equal(t, 2, inv.VCenter.VMs.Total)

	// Sum of cluster VMs should equal vCenter total
	var clusterTotal int
	for _, cluster := range inv.Clusters {
		clusterTotal += cluster.VMs.Total
	}
	assert.Equal(t, inv.VCenter.VMs.Total, clusterTotal)
}

func TestBuildInventory_PowerStates(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOff", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Verify power states
	assert.Equal(t, 2, inv.VCenter.VMs.PowerStates["poweredOn"])
	assert.Equal(t, 1, inv.VCenter.VMs.PowerStates["poweredOff"])
}

func TestBuildInventory_MigrationIssues(t *testing.T) {
	// Use warning validator to populate concerns
	parser, _, cleanup := setupTestParser(t, &testWarningValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOff", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Verify migration warnings are populated
	require.NotEmpty(t, inv.VCenter.VMs.MigrationWarnings, "Migration warnings should be populated")
	assert.Equal(t, "test.warning", inv.VCenter.VMs.MigrationWarnings[0].ID)
	assert.Equal(t, 2, inv.VCenter.VMs.MigrationWarnings[0].Count, "Warning count should match VM count")
}

func TestBuildInventory_ResourceBreakdowns(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Verify CPU cores total (4 + 2 = 6)
	assert.Equal(t, 6, inv.VCenter.VMs.CPUCores.Total)

	// Verify RAM total (8192 + 4096 = 12288 MB = 12 GB)
	assert.Equal(t, 12, inv.VCenter.VMs.RamGB.Total)
}

func TestBuildInventory_InfraData(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "PowerEdge", "Vendor": "Dell", "Host": "esxi-host-1", "Config status": "green"},
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "16", "# CPU": "2", "Object ID": "host-002", "# Memory": "65536", "Model": "ProLiant", "Vendor": "HP", "Host": "esxi-host-2", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Verify hosts are populated
	assert.Equal(t, 2, inv.VCenter.Infra.TotalHosts)
	assert.Len(t, inv.VCenter.Infra.Hosts, 2)

	// Verify datastores are populated
	require.NotEmpty(t, inv.VCenter.Infra.Datastores)
	assert.Equal(t, inventory.StorageProtocolBlock, inv.VCenter.Infra.Datastores[0].StorageProtocol)
}

func TestBuildInventory_ClusterInventories(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Per-cluster inventories should have correct structure
	require.Len(t, inv.Clusters, 1)

	for _, clusterData := range inv.Clusters {
		// Per-cluster should have 1 datacenter and 1 cluster
		assert.Equal(t, 1, clusterData.Infra.TotalDatacenters)
		assert.Equal(t, []int{1}, clusterData.Infra.ClustersPerDatacenter)
	}
}

func TestBuildInventory_EmptyData(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	// Empty vms and hosts
	vms := []map[string]string{}
	hosts := []map[string]string{}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	result, err := parser.IngestRvTools(ctx, tmpFile)
	require.Error(t, err)
	var validation *SchemaValidationError
	require.ErrorAs(t, err, &validation)
	require.Equal(t, CodeNoVMs, validation.Result.Errors[0].Code)
	require.Equal(t, "No VMs found in vInfo sheet - cannot build inventory without VM data", validation.Result.Errors[0].Message)
	require.True(t, result.HasErrors())
}

func TestValidation_ErrorCodes(t *testing.T) {
	defaultHosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tests := []struct {
		name           string
		vms            []map[string]string
		hosts          []map[string]string
		customHeaders  []string // if set, uses createTestExcelWithCustomHeaders
		expectedCodes  []string // codes that must be present
		forbiddenCodes []string // codes that must NOT be present
	}{
		{
			name:           "empty vInfo with missing VM ID column reports NO_VMS only",
			customHeaders:  []string{"VM", "Host", "CPUs", "Memory", "Powerstate", "Cluster", "Datacenter"},
			vms:            []map[string]string{},
			expectedCodes:  []string{CodeNoVMs},
			forbiddenCodes: []string{CodeMissingVMID, CodeMissingVMName},
		},
		{
			name:           "rows without VM IDs report MISSING_VM_ID",
			vms:            []map[string]string{{"VM": "vm-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"}},
			hosts:          defaultHosts,
			expectedCodes:  []string{CodeMissingVMID},
			forbiddenCodes: []string{CodeNoVMs},
		},
		{
			name:           "rows without VM names report MISSING_VM_NAME",
			vms:            []map[string]string{{"VM ID": "vm-001", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"}},
			hosts:          defaultHosts,
			expectedCodes:  []string{CodeMissingVMName},
			forbiddenCodes: []string{CodeNoVMs},
		},
		{
			name:           "missing VM ID column and empty VM values reports query error and missing name",
			customHeaders:  []string{"VM", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate", "Cluster", "Datacenter"},
			vms:            []map[string]string{{"VM": "", "VI SDK UUID": "550e8400-e29b-41d4-a716-446655440000", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"}},
			expectedCodes:  []string{CodeColumnValidationFailed, CodeMissingVMName},
			forbiddenCodes: []string{CodeNoVMs},
		},
		{
			name:           "metadata import preserves missing VM ID schema reporting",
			customHeaders:  []string{"VM", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate", "Cluster", "Annotation", "Team", "Datacenter"},
			vms:            []map[string]string{{"VM": "vm-1", "VI SDK UUID": "uuid", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Team": "Finance", "Datacenter": "dc1"}},
			expectedCodes:  []string{CodeColumnValidationFailed},
			forbiddenCodes: []string{CodeNoVMs},
		},
		{
			name:           "missing Cluster column reports MISSING_CLUSTER",
			customHeaders:  []string{"VM", "VM ID", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate", "Datacenter"},
			vms:            []map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "550e8400-e29b-41d4-a716-446655440000", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Datacenter": "dc1"}},
			expectedCodes:  []string{CodeMissingCluster},
			forbiddenCodes: []string{CodeNoVMs, CodeMissingVMID, CodeMissingVMName},
		},
		{
			name:           "empty Cluster values reports MISSING_CLUSTER",
			customHeaders:  []string{"VM", "VM ID", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate", "Cluster", "Datacenter"},
			vms:            []map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "550e8400-e29b-41d4-a716-446655440000", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "", "Datacenter": "dc1"}},
			expectedCodes:  []string{CodeMissingCluster},
			forbiddenCodes: []string{CodeNoVMs, CodeMissingVMID, CodeMissingVMName},
		},
		{
			name:           "missing VI SDK UUID column reports MISSING_VI_SDK_UUID",
			customHeaders:  []string{"VM", "VM ID", "Host", "CPUs", "Memory", "Powerstate", "Cluster", "Datacenter"},
			vms:            []map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"}},
			expectedCodes:  []string{CodeMissingVISDKUUID},
			forbiddenCodes: []string{CodeNoVMs},
		},
		{
			name:           "empty VI SDK UUID values report MISSING_VI_SDK_UUID",
			customHeaders:  []string{"VM", "VM ID", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate", "Cluster", "Datacenter"},
			vms:            []map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"}},
			expectedCodes:  []string{CodeMissingVISDKUUID},
			forbiddenCodes: []string{CodeNoVMs},
		},
		{
			name:           "whitespace-only VI SDK UUID values report MISSING_VI_SDK_UUID",
			customHeaders:  []string{"VM", "VM ID", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate", "Cluster", "Datacenter"},
			vms:            []map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "   ", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"}},
			expectedCodes:  []string{CodeMissingVISDKUUID},
			forbiddenCodes: []string{CodeNoVMs},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()

			var tmpFile string
			if tt.customHeaders != nil {
				tmpFile = createTestExcelWithCustomHeaders(t, tt.customHeaders, tt.vms)
			} else {
				tmpFile = createTestExcel(t, defaultStandardSheets(tt.vms, tt.hosts)...)
			}

			result, err := parser.IngestRvTools(context.Background(), tmpFile)
			require.True(t, result.HasErrors())
			require.EqualError(t, err, result.Error().Error())

			errorCodes := make(map[string]bool)
			for _, e := range result.Errors {
				errorCodes[e.Code] = true
			}
			for _, code := range tt.expectedCodes {
				assert.True(t, errorCodes[code], "expected error code %s", code)
			}
			for _, code := range tt.forbiddenCodes {
				assert.False(t, errorCodes[code], "unexpected error code %s", code)
			}
		})
	}
}

func TestBuildInventory_MultiCluster(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-2", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster2", "Datacenter": "dc1"},
		{"VM": "vm-4", "VM ID": "vm-004", "VI SDK UUID": "uuid-4", "Host": "esxi-host-2", "CPUs": "8", "Memory": "16384", "Powerstate": "poweredOff", "Cluster": "cluster2", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
		{"Datacenter": "dc1", "Cluster": "cluster2", "# Cores": "16", "# CPU": "2", "Object ID": "host-002", "# Memory": "65536", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// VCenter should have all 4 VMs
	assert.Equal(t, 4, inv.VCenter.VMs.Total)

	// Should have 2 clusters
	assert.Len(t, inv.Clusters, 2)

	// Sum of cluster VMs should equal vCenter total
	var clusterTotal int
	for _, cluster := range inv.Clusters {
		clusterTotal += cluster.VMs.Total
	}
	assert.Equal(t, 4, clusterTotal)
}

func TestResolveClusterID(t *testing.T) {
	tests := []struct {
		name           string
		clusterName    string
		objectIDs      map[string]string
		datacenters    map[string]string
		vcenterID      string
		expectObjectID bool // if true, expect the objectID value
		expectedID     string
	}{
		{
			name:           "uses Object ID from vCluster when available",
			clusterName:    "cluster1",
			objectIDs:      map[string]string{"cluster1": "domain-c123"},
			datacenters:    map[string]string{"cluster1": "dc1"},
			vcenterID:      "vcenter-uuid",
			expectObjectID: true,
			expectedID:     "domain-c123",
		},
		{
			name:           "falls back to generated ID when missing",
			clusterName:    "cluster2",
			objectIDs:      map[string]string{"cluster1": "domain-c123"},
			datacenters:    map[string]string{"cluster2": "dc1"},
			vcenterID:      "vcenter-uuid",
			expectObjectID: false,
		},
		{
			name:           "handles empty maps",
			clusterName:    "cluster1",
			objectIDs:      map[string]string{},
			datacenters:    map[string]string{},
			vcenterID:      "vcenter-uuid",
			expectObjectID: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := resolveClusterID(tt.clusterName, tt.objectIDs, tt.datacenters, tt.vcenterID)

			if tt.expectObjectID {
				assert.Equal(t, tt.expectedID, result)
			} else {
				// Should be a generated ID in format cluster-{16hexchars}
				assert.True(t, strings.HasPrefix(result, "cluster-"), "Generated ID should start with 'cluster-'")
				assert.Len(t, result, len("cluster-")+16, "Generated ID should have correct length")
			}
		})
	}
}

func TestGenerateClusterID(t *testing.T) {
	tests := []struct {
		name           string
		clusterName    string
		datacenterName string
		vcenterID      string
	}{
		{
			name:           "basic generation",
			clusterName:    "cluster1",
			datacenterName: "dc1",
			vcenterID:      "vcenter-uuid",
		},
		{
			name:           "different cluster",
			clusterName:    "cluster2",
			datacenterName: "dc1",
			vcenterID:      "vcenter-uuid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := generateClusterID(tt.clusterName, tt.datacenterName, tt.vcenterID)

			// Verify format: cluster-{16hexchars}
			assert.True(t, strings.HasPrefix(id, "cluster-"))
			assert.Len(t, id, len("cluster-")+16)

			// Verify determinism - same inputs produce same output
			id2 := generateClusterID(tt.clusterName, tt.datacenterName, tt.vcenterID)
			assert.Equal(t, id, id2, "Same inputs should produce same output")
		})
	}

	// Test that different inputs produce different outputs
	id1 := generateClusterID("cluster1", "dc1", "vcenter-1")
	id2 := generateClusterID("cluster2", "dc1", "vcenter-1")
	id3 := generateClusterID("cluster1", "dc2", "vcenter-1")
	id4 := generateClusterID("cluster1", "dc1", "vcenter-2")

	assert.NotEqual(t, id1, id2, "Different cluster names should produce different IDs")
	assert.NotEqual(t, id1, id3, "Different datacenter names should produce different IDs")
	assert.NotEqual(t, id1, id4, "Different vCenter IDs should produce different IDs")
}

func TestBuildInventory_Overcommitment(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	// VMs that consume resources
	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "8", "Memory": "16384", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "8", "Memory": "16384", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	// Host with 8 cores and 32GB memory
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// With hosts, overcommitment should be calculated
	// 2 VMs with 8 vCPUs each = 16 vCPUs, host has 8 cores = 2.0 overcommit
	require.NotNil(t, inv.VCenter.Infra.CPUOverCommitment)
	assert.Equal(t, 2.0, *inv.VCenter.Infra.CPUOverCommitment)

	// Memory: 2 VMs with 16GB each = 32GB, host has 32GB = 1.0 overcommit
	require.NotNil(t, inv.VCenter.Infra.MemoryOverCommitment)
	assert.Equal(t, 1.0, *inv.VCenter.Infra.MemoryOverCommitment)
}

func TestBuildInventory_StandaloneHostDetection(t *testing.T) {
	cases := []struct {
		name      string
		vms       []map[string]string
		hosts     []map[string]string
		vClusters []map[string]string
		want      bool
	}{
		{
			name: "standalone host present",
			vms: []map[string]string{
				{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
				{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-2", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Datacenter": "dc1"},
			},
			hosts: []map[string]string{
				{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
				// no "Cluster" key: standalone host, not managed by any vCenter cluster
				{"Datacenter": "dc1", "# Cores": "8", "# CPU": "2", "Object ID": "host-002", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
			},
			want: true,
		},
		{
			name: "all hosts clustered",
			vms: []map[string]string{
				{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
			},
			hosts: []map[string]string{
				{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
			},
			want: false,
		},
		{
			name: "RVTools standalone-host VM placeholder",
			vms: []map[string]string{
				{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
			},
			hosts: []map[string]string{
				{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
				// DuckDB reads RVTools' empty shared-string cell as "VM".
				{"Datacenter": "dc1", "Cluster": "VM", "# Cores": "8", "# CPU": "2", "Object ID": "host-002", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
			},
			vClusters: []map[string]string{{"Name": "cluster1", "Object ID": "domain-c1", "DRS enabled": "false", "HA enabled": "false"}},
			want:      true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()

			sheets := defaultStandardSheets(tc.vms, tc.hosts)
			if tc.vClusters != nil {
				sheets[3].Rows = tc.vClusters
			}
			tmpFile := createTestExcel(t, sheets...)

			ctx := context.Background()
			_, err := parser.IngestRvTools(ctx, tmpFile)
			require.NoError(t, err)

			inv, err := parser.BuildInventory(ctx, nil)
			require.NoError(t, err)

			assert.Equal(t, tc.want, inv.VCenter.Infra.StandaloneHostsDetected)
		})
	}
}

func TestBuildInventory_MigratableCounts(t *testing.T) {
	// Use critical validator to make VMs not migratable
	parser, _, cleanup := setupTestParser(t, &testCriticalValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// With critical concerns, VMs should not be migratable
	assert.Equal(t, 2, inv.VCenter.VMs.Total)
	assert.Equal(t, 0, inv.VCenter.VMs.TotalMigratable, "VMs with critical concerns should not be migratable")

	// Critical concerns should be in NotMigratableReasons
	require.NotEmpty(t, inv.VCenter.VMs.NotMigratableReasons)
	assert.Equal(t, "test.critical", inv.VCenter.VMs.NotMigratableReasons[0].ID)
}

func TestBuildInventory_MigratableWithWarnings(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testWarningValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// With warning concerns (no critical), VMs should be migratable but with warnings
	assert.Equal(t, 2, inv.VCenter.VMs.Total)
	assert.Equal(t, 2, inv.VCenter.VMs.TotalMigratable, "VMs with only warnings should be migratable")
	assert.Equal(t, 2, inv.VCenter.VMs.TotalMigratableWithWarnings, "VMs with warnings should be counted")
}

// TestBuildInventory_MinimalSchema tests that a file with only VM ID, VM, Cluster, and VI SDK UUID
// columns (the minimal required schema for RVTools) correctly ingests VMs and builds an inventory.
func TestBuildInventory_MinimalSchema(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vcUUID := "550e8400-e29b-41d4-a716-446655440000"
	minimalHeaders := []string{"VM ID", "VM", "Cluster", "VI SDK UUID"}
	vms := []map[string]string{
		{"VM ID": "vm-100", "VM": "VM-SRV-0000", "Cluster": "cluster-1", "VI SDK UUID": vcUUID},
		{"VM ID": "vm-101", "VM": "VM-SRV-0001", "Cluster": "cluster-1", "VI SDK UUID": vcUUID},
		{"VM ID": "vm-102", "VM": "VM-SRV-0002", "Cluster": "cluster-1", "VI SDK UUID": vcUUID},
	}

	tmpFile := createTestExcelWithCustomHeaders(t, minimalHeaders, vms)

	ctx := context.Background()
	result, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)
	require.True(t, result.IsValid(), "Minimal required schema should pass validation: %v", result.Errors)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, 3, inv.VCenter.VMs.Total, "Should have 3 VMs from minimal schema")
	assert.Equal(t, vcUUID, inv.VCenterID, "VCenterID should be populated from VI SDK UUID column")
}

// TestBuildInventory_LegacyRVToolsColumnNames ingests workbooks that use pre-3.9 and MB-era
// column headers; normalization should map them to the canonical schema.
func TestBuildInventory_LegacyRVToolsColumnNames(t *testing.T) {
	vcUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	vmUUID := "00112233-4455-6677-8899-aabbccddeeff"
	smbiosUUID := "aabbccdd-eeff-0011-2233-445566778899"

	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "c1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-1", "Config status": "green"},
	}
	clustersRows := []map[string]string{{"Name": "c1", "Object ID": "domain-c1"}}

	testCases := []struct {
		name                    string
		vInfoHeaders            []string
		vmData                  map[string]string
		vDatastoreHeaders       []string
		datastoreData           map[string]string
		vDiskHeaders            []string
		diskData                map[string]string
		expectVCenterID         string
		expectStorageUsed       int64
		expectProvisionedMiB    int32
		expectDiskCapacity      int64
		expectDatastoreFree     float64
		expectDatastoreCapacity float64
		expectSMBIOSUUID        string
		expectEnableUUID        *bool
	}{
		{
			name: "vCenter UUID and In use MB (lowercase)",
			vInfoHeaders: []string{
				"VM", "VM ID", "Cluster", "vCenter UUID", "Host", "CPUs", "Memory", "Powerstate",
				"Datacenter", "In use MB", "Provisioned MB", "VM UUID",
			},
			vmData: map[string]string{
				"VM": "legacy-vm-1", "VM ID": "vm-1", "Cluster": "c1", "vCenter UUID": vcUUID,
				"Host": "esxi-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Datacenter": "dc1",
				"In use MB": "512", "Provisioned MB": "10240", "VM UUID": vmUUID,
			},
			vDatastoreHeaders: []string{"Hosts", "Address", "Name", "Object ID", "Free MB", "MHA", "Capacity MB", "Type"},
			datastoreData: map[string]string{
				"Hosts": "esxi-1", "Address": "10.0.0.1", "Name": "ds-1", "Object ID": "ds-obj-1",
				"Free MB": "1024", "MHA": "false", "Capacity MB": "5120", "Type": "VMFS",
			},
			vDiskHeaders: []string{
				"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MB",
				"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
				"Thin", "Controller", "Label", "SCSI Unit #",
			},
			diskData:                map[string]string{"VM ID": "vm-1", "Disk Key": "2000", "Unit #": "0", "Path": "[ds-1] vm/disk.vmdk", "Capacity MB": "2048", "Sharing mode": "false"},
			expectVCenterID:         vcUUID,
			expectStorageUsed:       512 * 1024 * 1024,
			expectProvisionedMiB:    10240,
			expectDiskCapacity:      2048,
			expectDatastoreFree:     1024.0,
			expectDatastoreCapacity: 5120.0,
			expectSMBIOSUUID:        vmUUID, // Pre-4.3.1: VM UUID column contained SMBIOS UUID
			expectEnableUUID:        nil,
		},
		{
			name: "In Use MB (capital U) and In use MiB variant",
			vInfoHeaders: []string{
				"VM", "VM ID", "Cluster", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate",
				"Datacenter", "In Use MB", "Provisioned MB", "VM UUID",
			},
			vmData: map[string]string{
				"VM": "legacy-vm-2", "VM ID": "vm-2", "Cluster": "c1", "VI SDK UUID": vcUUID,
				"Host": "esxi-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Datacenter": "dc1",
				"In Use MB": "1024", "Provisioned MB": "20480", "VM UUID": vmUUID,
			},
			vDatastoreHeaders: []string{"Hosts", "Address", "Name", "Object ID", "Free MiB", "MHA", "Capacity MiB", "Type"},
			datastoreData: map[string]string{
				"Hosts": "esxi-1", "Address": "10.0.0.2", "Name": "ds-2", "Object ID": "ds-obj-2",
				"Free MiB": "2048", "MHA": "false", "Capacity MiB": "10240", "Type": "NFS",
			},
			vDiskHeaders: []string{
				"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
				"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
				"Thin", "Controller", "Label", "SCSI Unit #",
			},
			diskData:                map[string]string{"VM ID": "vm-2", "Disk Key": "2000", "Unit #": "0", "Path": "[ds-2] vm/disk.vmdk", "Capacity MiB": "4096", "Sharing mode": "false"},
			expectVCenterID:         vcUUID,
			expectStorageUsed:       1024 * 1024 * 1024,
			expectProvisionedMiB:    20480,
			expectDiskCapacity:      4096,
			expectDatastoreFree:     2048.0,
			expectDatastoreCapacity: 10240.0,
			expectSMBIOSUUID:        vmUUID,
			expectEnableUUID:        nil,
		},
		{
			name: "In use MiB (lowercase m) variant",
			vInfoHeaders: []string{
				"VM", "VM ID", "Cluster", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate",
				"Datacenter", "In use MiB", "Provisioned MiB", "VM UUID",
			},
			vmData: map[string]string{
				"VM": "legacy-vm-3", "VM ID": "vm-3", "Cluster": "c1", "VI SDK UUID": vcUUID,
				"Host": "esxi-1", "CPUs": "8", "Memory": "16384", "Powerstate": "poweredOn", "Datacenter": "dc1",
				"In use MiB": "2048", "Provisioned MiB": "40960", "VM UUID": vmUUID,
			},
			vDatastoreHeaders: []string{"Hosts", "Address", "Name", "Object ID", "Free MiB", "MHA", "Capacity MiB", "Type"},
			datastoreData: map[string]string{
				"Hosts": "esxi-1", "Address": "10.0.0.3", "Name": "ds-3", "Object ID": "ds-obj-3",
				"Free MiB": "4096", "MHA": "false", "Capacity MiB": "20480", "Type": "VMFS",
			},
			vDiskHeaders: []string{
				"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
				"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
				"Thin", "Controller", "Label", "SCSI Unit #",
			},
			diskData:                map[string]string{"VM ID": "vm-3", "Disk Key": "2000", "Unit #": "0", "Path": "[ds-3] vm/disk.vmdk", "Capacity MiB": "8192", "Sharing mode": "false"},
			expectVCenterID:         vcUUID,
			expectStorageUsed:       2048 * 1024 * 1024,
			expectProvisionedMiB:    40960,
			expectDiskCapacity:      8192,
			expectDatastoreFree:     4096.0,
			expectDatastoreCapacity: 20480.0,
			expectSMBIOSUUID:        vmUUID,
			expectEnableUUID:        nil,
		},
		{
			name: "SMBIOS UUID column present (modern 4.4.1+)",
			vInfoHeaders: []string{
				"VM", "VM ID", "Cluster", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate",
				"Datacenter", "In Use MiB", "Provisioned MiB", "VM UUID", "SMBIOS UUID",
			},
			vmData: map[string]string{
				"VM": "modern-vm", "VM ID": "vm-4", "Cluster": "c1", "VI SDK UUID": vcUUID,
				"Host": "esxi-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Datacenter": "dc1",
				"In Use MiB": "512", "Provisioned MiB": "10240", "VM UUID": vmUUID, "SMBIOS UUID": smbiosUUID,
			},
			vDatastoreHeaders: []string{"Hosts", "Address", "Name", "Object ID", "Free MiB", "MHA", "Capacity MiB", "Type"},
			datastoreData: map[string]string{
				"Hosts": "esxi-1", "Address": "10.0.0.4", "Name": "ds-4", "Object ID": "ds-obj-4",
				"Free MiB": "1024", "MHA": "false", "Capacity MiB": "5120", "Type": "VMFS",
			},
			vDiskHeaders: []string{
				"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
				"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
				"Thin", "Controller", "Label", "SCSI Unit #",
			},
			diskData:                map[string]string{"VM ID": "vm-4", "Disk Key": "2000", "Unit #": "0", "Path": "[ds-4] vm/disk.vmdk", "Capacity MiB": "2048", "Sharing mode": "false"},
			expectVCenterID:         vcUUID,
			expectStorageUsed:       512 * 1024 * 1024,
			expectProvisionedMiB:    10240,
			expectDiskCapacity:      2048,
			expectDatastoreFree:     1024.0,
			expectDatastoreCapacity: 5120.0,
			expectSMBIOSUUID:        smbiosUUID, // Should use SMBIOS UUID column, not VM UUID
			expectEnableUUID:        nil,
		},
		{
			name: "disk.EnableUUID legacy variant",
			vInfoHeaders: []string{
				"VM", "VM ID", "Cluster", "VI SDK UUID", "Host", "CPUs", "Memory", "Powerstate",
				"Datacenter", "In Use MiB", "Provisioned MiB", "VM UUID", "disk.EnableUUID",
			},
			vmData: map[string]string{
				"VM": "legacy-vm-5", "VM ID": "vm-5", "Cluster": "c1", "VI SDK UUID": vcUUID,
				"Host": "esxi-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Datacenter": "dc1",
				"In Use MiB": "512", "Provisioned MiB": "10240", "VM UUID": vmUUID, "disk.EnableUUID": "true",
			},
			vDatastoreHeaders: []string{"Hosts", "Address", "Name", "Object ID", "Free MiB", "MHA", "Capacity MiB", "Type"},
			datastoreData: map[string]string{
				"Hosts": "esxi-1", "Address": "10.0.0.5", "Name": "ds-5", "Object ID": "ds-obj-5",
				"Free MiB": "1024", "MHA": "false", "Capacity MiB": "5120", "Type": "VMFS",
			},
			vDiskHeaders: []string{
				"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
				"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
				"Thin", "Controller", "Label", "SCSI Unit #",
			},
			diskData:                map[string]string{"VM ID": "vm-5", "Disk Key": "2000", "Unit #": "0", "Path": "[ds-5] vm/disk.vmdk", "Capacity MiB": "2048", "Sharing mode": "false"},
			expectVCenterID:         vcUUID,
			expectStorageUsed:       512 * 1024 * 1024,
			expectProvisionedMiB:    10240,
			expectDiskCapacity:      2048,
			expectDatastoreFree:     1024.0,
			expectDatastoreCapacity: 5120.0,
			expectSMBIOSUUID:        vmUUID,
			expectEnableUUID:        boolPtr(true),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()

			vms := []map[string]string{tc.vmData}
			vDatastoreRows := []map[string]string{tc.datastoreData}
			disks := []map[string]string{tc.diskData}

			sheets := []ExcelSheet{
				NewExcelSheet("vInfo", tc.vInfoHeaders, vms),
				NewExcelSheet("vHost", vHostHeaders, hosts),
				NewExcelSheet("vDatastore", tc.vDatastoreHeaders, vDatastoreRows),
				NewExcelSheet("vCluster", vClusterHeaders, clustersRows),
				NewExcelSheet("vDisk", tc.vDiskHeaders, disks),
			}
			tmpFile := createTestExcel(t, sheets...)

			ctx := context.Background()
			result, err := parser.IngestRvTools(ctx, tmpFile)
			require.NoError(t, err)
			require.True(t, result.IsValid(), "legacy headers should pass validation: %v", result.Errors)

			inv, err := parser.BuildInventory(ctx, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.expectVCenterID, inv.VCenterID, "VCenterID mismatch")
			assert.Equal(t, 1, inv.VCenter.VMs.Total, "VM count mismatch")

			// Assert datastore values, not just presence
			require.Len(t, inv.VCenter.Infra.Datastores, 1, "should have exactly one datastore")
			ds := inv.VCenter.Infra.Datastores[0]
			assert.Equal(t, tc.expectDatastoreFree/1024.0, ds.FreeCapacityGB, "Free capacity GB mismatch")
			assert.Equal(t, tc.expectDatastoreCapacity/1024.0, ds.TotalCapacityGB, "Total capacity GB mismatch")

			vmsOut, err := parser.VMs(ctx, Filters{}, Options{})
			require.NoError(t, err)
			require.Len(t, vmsOut, 1, "should have exactly one VM")
			vm := vmsOut[0]

			assert.Equal(t, tc.expectStorageUsed, vm.StorageUsed, "StorageUsed mismatch")
			assert.Equal(t, tc.expectProvisionedMiB, vm.ProvisionedMiB, "ProvisionedMiB mismatch")
			assert.Equal(t, tc.expectSMBIOSUUID, vm.UUID, "SMBIOS UUID mismatch")

			if tc.expectEnableUUID != nil {
				assert.Equal(t, *tc.expectEnableUUID, vm.DiskEnableUuid, "EnableUUID mismatch")
			}

			require.Len(t, vm.Disks, 1, "should have exactly one disk")
			assert.Equal(t, tc.expectDiskCapacity, vm.Disks[0].Capacity, "Disk capacity mismatch")
		})
	}
}

func boolPtr(b bool) *bool {
	return &b
}

// TestBuildInventory_VMsWithSharedDisksCount ingests Excel with vDisk data and asserts
// VMsWithSharedDisksCount returns the count of VMs that have at least one shared disk.
func TestBuildInventory_VMsWithSharedDisksCount(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-4", "VM ID": "vm-004", "VI SDK UUID": "uuid-4", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster2", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
		{"Datacenter": "dc1", "Cluster": "cluster2", "# Cores": "8", "# CPU": "2", "Object ID": "host-002", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
	}
	// vm-001: one shared disk -> counted
	// vm-002: only non-shared disks -> not counted
	// vm-003: one shared, one non-shared -> counted
	// vm-004: one shared (cluster2) -> counted; filter by cluster1 should exclude it
	vDiskHeaders := []string{
		"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
		"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
		"Thin", "Controller", "Label", "SCSI Unit #",
	}
	disks := []map[string]string{
		{"VM ID": "vm-001", "Disk Key": "2000", "Unit #": "0", "Path": "[ds1] vm-1/disk.vmdk", "Capacity MiB": "10240", "Sharing mode": "true"},
		{"VM ID": "vm-002", "Disk Key": "2001", "Unit #": "0", "Path": "[ds1] vm-2/disk.vmdk", "Capacity MiB": "8192", "Sharing mode": "false"},
		{"VM ID": "vm-003", "Disk Key": "2002", "Unit #": "0", "Path": "[ds1] vm-3/disk0.vmdk", "Capacity MiB": "4096", "Sharing mode": "true"},
		{"VM ID": "vm-003", "Disk Key": "2003", "Unit #": "1", "Path": "[ds1] vm-3/disk1.vmdk", "Capacity MiB": "2048", "Sharing mode": "false"},
		{"VM ID": "vm-004", "Disk Key": "2004", "Unit #": "0", "Path": "[ds1] vm-4/disk.vmdk", "Capacity MiB": "4096", "Sharing mode": "true"},
	}

	tmpFile := createTestExcel(t, append(defaultStandardSheets(vms, hosts), NewExcelSheet("vDisk", vDiskHeaders, disks))...)
	defer func() { _ = os.Remove(tmpFile) }()

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	// No filter: 3 VMs with at least one shared disk (vm-001, vm-003, vm-004)
	count, err := parser.VMsWithSharedDisksCount(ctx, Filters{})
	require.NoError(t, err)
	assert.Equal(t, 3, count, "VMs with at least one shared disk (vm-001, vm-003, vm-004)")

	// Filter by cluster1: 2 VMs (vm-001, vm-003); vm-004 is in cluster2
	countCluster1, err := parser.VMsWithSharedDisksCount(ctx, Filters{Cluster: "cluster1"})
	require.NoError(t, err)
	assert.Equal(t, 2, countCluster1, "VMs with shared disks in cluster1 only")

	countCluster2, err := parser.VMsWithSharedDisksCount(ctx, Filters{Cluster: "cluster2"})
	require.NoError(t, err)
	assert.Equal(t, 1, countCluster2, "VMs with shared disks in cluster2 only")

	// Same count must also be wired through BuildInventory -> VMsData.TotalWithSharedDisks
	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, 3, inv.VCenter.VMs.TotalWithSharedDisks, "TotalWithSharedDisks should be wired through BuildInventory")
}

// TestBuildInventory_VMsWithRDMCount ingests Excel with vDisk data and asserts
// VMsWithRDMCount returns the count of VMs that have at least one RDM disk.
func TestBuildInventory_VMsWithRDMCount(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-4", "VM ID": "vm-004", "VI SDK UUID": "uuid-4", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster2", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
		{"Datacenter": "dc1", "Cluster": "cluster2", "# Cores": "8", "# CPU": "2", "Object ID": "host-002", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
	}
	// vm-001: one RDM disk -> counted
	// vm-002: only non-RDM disks -> not counted
	// vm-003: one RDM, one non-RDM -> counted
	// vm-004: one RDM (cluster2) -> counted; filter by cluster1 should exclude it
	vDiskHeaders := []string{
		"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
		"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
		"Thin", "Controller", "Label", "SCSI Unit #",
	}
	disks := []map[string]string{
		{"VM ID": "vm-001", "Disk Key": "2000", "Unit #": "0", "Path": "[ds1] vm-1/disk.vmdk", "Capacity MiB": "10240", "Raw": "true"},
		{"VM ID": "vm-002", "Disk Key": "2001", "Unit #": "0", "Path": "[ds1] vm-2/disk.vmdk", "Capacity MiB": "8192", "Raw": "false"},
		{"VM ID": "vm-003", "Disk Key": "2002", "Unit #": "0", "Path": "[ds1] vm-3/disk0.vmdk", "Capacity MiB": "4096", "Raw": "true"},
		{"VM ID": "vm-003", "Disk Key": "2003", "Unit #": "1", "Path": "[ds1] vm-3/disk1.vmdk", "Capacity MiB": "2048", "Raw": "false"},
		{"VM ID": "vm-004", "Disk Key": "2004", "Unit #": "0", "Path": "[ds1] vm-4/disk.vmdk", "Capacity MiB": "4096", "Raw": "true"},
	}

	tmpFile := createTestExcel(t, append(defaultStandardSheets(vms, hosts), NewExcelSheet("vDisk", vDiskHeaders, disks))...)
	defer func() { _ = os.Remove(tmpFile) }()

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	// No filter: 3 VMs with at least one RDM disk (vm-001, vm-003, vm-004)
	count, err := parser.VMsWithRDMCount(ctx, Filters{})
	require.NoError(t, err)
	assert.Equal(t, 3, count, "VMs with at least one RDM disk (vm-001, vm-003, vm-004)")

	// Filter by cluster1: 2 VMs (vm-001, vm-003); vm-004 is in cluster2
	countCluster1, err := parser.VMsWithRDMCount(ctx, Filters{Cluster: "cluster1"})
	require.NoError(t, err)
	assert.Equal(t, 2, countCluster1, "VMs with RDM disks in cluster1 only")

	countCluster2, err := parser.VMsWithRDMCount(ctx, Filters{Cluster: "cluster2"})
	require.NoError(t, err)
	assert.Equal(t, 1, countCluster2, "VMs with RDM disks in cluster2 only")

	// No RDM VMs at all -> 0, not error
	noneCluster, err := parser.VMsWithRDMCount(ctx, Filters{Cluster: "nonexistent"})
	require.NoError(t, err)
	assert.Equal(t, 0, noneCluster, "no matching cluster yields zero, not an error")

	// Same count must also be wired through BuildInventory -> VMsData.TotalWithRDM
	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, 3, inv.VCenter.VMs.TotalWithRDM, "TotalWithRDM should be wired through BuildInventory")
}

// TestBuildInventory_VMsWithFaultToleranceCount ingests Excel with vInfo "FT State" values
// and asserts VMsWithFaultToleranceCount returns the count of VMs with Fault Tolerance enabled.
func TestBuildInventory_VMsWithFaultToleranceCount(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	// vm-001: FT State "primary" -> enabled, counted
	// vm-002: FT State "notConfigured" -> not counted
	// vm-003: FT State "" (unset) -> not counted
	// vm-004: FT State "secondary" (cluster2) -> counted; filter by cluster1 should exclude it
	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1", "FT State": "primary"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1", "FT State": "notConfigured"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-4", "VM ID": "vm-004", "VI SDK UUID": "uuid-4", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster2", "Datacenter": "dc1", "FT State": "secondary"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
		{"Datacenter": "dc1", "Cluster": "cluster2", "# Cores": "8", "# CPU": "2", "Object ID": "host-002", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)
	defer func() { _ = os.Remove(tmpFile) }()

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	// No filter: 2 VMs with FT enabled (vm-001, vm-004)
	count, err := parser.VMsWithFaultToleranceCount(ctx, Filters{})
	require.NoError(t, err)
	assert.Equal(t, 2, count, "VMs with FT enabled (vm-001, vm-004)")

	// Filter by cluster1: 1 VM (vm-001); vm-004 is in cluster2
	countCluster1, err := parser.VMsWithFaultToleranceCount(ctx, Filters{Cluster: "cluster1"})
	require.NoError(t, err)
	assert.Equal(t, 1, countCluster1, "VMs with FT enabled in cluster1 only")

	countCluster2, err := parser.VMsWithFaultToleranceCount(ctx, Filters{Cluster: "cluster2"})
	require.NoError(t, err)
	assert.Equal(t, 1, countCluster2, "VMs with FT enabled in cluster2 only")

	// VM list filter: vm-001 is FT-enabled; vm-002 is not.
	countVMList, err := parser.VMsWithFaultToleranceCount(ctx, Filters{VMList: []string{"vm-001", "vm-002"}})
	require.NoError(t, err)
	assert.Equal(t, 1, countVMList, "VM list filter includes only FT-enabled VMs in the requested list")

	// Filter by a cluster with zero FT VMs must return 0, not error
	countEmpty, err := parser.VMsWithFaultToleranceCount(ctx, Filters{Cluster: "nonexistent-cluster"})
	require.NoError(t, err)
	assert.Equal(t, 0, countEmpty, "cluster with no VMs returns 0, not error")

	// migration_excluded VMs must not be counted, even if FT-enabled
	_, err = parser.db.ExecContext(ctx, `UPDATE vinfo SET "migration_excluded" = true WHERE "VM ID" = 'vm-001'`)
	require.NoError(t, err)

	countAfterExclusion, err := parser.VMsWithFaultToleranceCount(ctx, Filters{})
	require.NoError(t, err)
	assert.Equal(t, 1, countAfterExclusion, "migration_excluded vm-001 should no longer be counted")
}

func TestPopulateComplexityOutOfScope(t *testing.T) {
	parser, db, cleanup := setupTestParser(t, nil)
	defer cleanup()
	ctx := context.Background()
	_, err := db.ExecContext(ctx, `
		INSERT INTO vinfo ("VM ID", "OS according to the VMware Tools", "OS according to the configuration file") VALUES
			('photon', 'VMware Photon OS (64-bit)', 'Other'),
			('crx', '', 'Photon CRX'),
			('esxi', 'VMware ESXi 8.0 or later', NULL),
			('unknown', 'Other', NULL);
		INSERT INTO vdisk ("VM ID", "Capacity MiB") VALUES
			('photon', 1048576), ('crx', 10485760), ('esxi', 52428800);`)
	require.NoError(t, err)
	require.NoError(t, parser.populateComplexity(ctx))

	dist, err := parser.ComplexityDistribution(ctx, Filters{})
	require.NoError(t, err)
	assert.Equal(t, 3, dist["-1"].VMCount)
	assert.Equal(t, 61.0, dist["-1"].TotalSizeTB)
	assert.Equal(t, 1, dist["0"].VMCount)
}

func TestBuildInventory_ComplexityDistributionWithDiskSize(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	// Three VMs:
	//   vm-1 (cluster-a): Easy (complexity=1), disk 2048 MiB ≈ 0.002 TB
	//   vm-2 (cluster-a): Medium (complexity=2), disk 10240 MiB ≈ 0.01 TB
	//   vm-3 (cluster-b): Unknown (complexity=0, DB default), disk 5120 MiB ≈ 0.005 TB
	vms := []map[string]string{
		{
			"VM": "vm-easy", "VM ID": "vm-1", "CPUs": "2", "Memory": "4096",
			"Powerstate": "poweredOn", "Cluster": "cluster-a", "Datacenter": "dc-1",
		},
		{
			"VM": "vm-medium", "VM ID": "vm-2", "CPUs": "4", "Memory": "8192",
			"Powerstate": "poweredOn", "Cluster": "cluster-a", "Datacenter": "dc-1",
		},
		{
			"VM": "vm-unknown", "VM ID": "vm-3", "CPUs": "2", "Memory": "4096",
			"Powerstate": "poweredOn", "Cluster": "cluster-b", "Datacenter": "dc-1",
		},
	}
	for _, vm := range vms {
		vm["VI SDK UUID"] = "test-vcenter-uuid"
	}

	hosts := []map[string]string{
		{"Host": "host-1", "Cluster": "cluster-a", "Datacenter": "dc-1", "# Cores": "8", "# CPU": "2", "# Memory": "65536"},
		{"Host": "host-2", "Cluster": "cluster-b", "Datacenter": "dc-1", "# Cores": "8", "# CPU": "2", "# Memory": "65536"},
	}
	vDiskHeaders := []string{
		"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
		"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
		"Thin", "Controller", "Label", "SCSI Unit #",
	}
	disks := []map[string]string{
		{"VM ID": "vm-1", "Disk Key": "2000", "Unit #": "0", "Path": "[ds1] vm-easy/disk.vmdk", "Capacity MiB": "2048", "Sharing mode": "false"},
		{"VM ID": "vm-2", "Disk Key": "2001", "Unit #": "0", "Path": "[ds1] vm-medium/disk.vmdk", "Capacity MiB": "10240", "Sharing mode": "false"},
		{"VM ID": "vm-3", "Disk Key": "2002", "Unit #": "0", "Path": "[ds1] vm-unknown/disk.vmdk", "Capacity MiB": "5120", "Sharing mode": "false"},
	}

	sheets := append(defaultStandardSheets(vms, hosts), NewExcelSheet("vDisk", vDiskHeaders, disks))
	f := createTestExcel(t, sheets...)
	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, f)
	require.NoError(t, err)

	// Manually set OsDiskComplexity: vm-1 → 1 (Easy), vm-2 → 2 (Medium).
	// vm-3 is intentionally left at the DB default (0 = Unknown).
	_, err = parser.db.ExecContext(ctx, `UPDATE vinfo SET "OsDiskComplexity" = 1 WHERE "VM ID" = 'vm-1'`)
	require.NoError(t, err)
	_, err = parser.db.ExecContext(ctx, `UPDATE vinfo SET "OsDiskComplexity" = 2 WHERE "VM ID" = 'vm-2'`)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, inv.VCenter)

	// New enriched field: vm count + disk size per complexity level
	enriched := inv.VCenter.VMs.ComplexityDistribution
	require.Contains(t, enriched, "1")
	require.Contains(t, enriched, "2")
	require.Contains(t, enriched, "0")

	assert.Equal(t, 1, enriched["1"].VMCount)
	assert.InDelta(t, 0.002, enriched["1"].TotalSizeTB, 0.001)
	assert.Equal(t, 1, enriched["2"].VMCount)
	assert.InDelta(t, 0.01, enriched["2"].TotalSizeTB, 0.001)
	assert.Equal(t, 1, enriched["0"].VMCount)
	assert.InDelta(t, 0.005, enriched["0"].TotalSizeTB, 0.001)

	// Old field: derived integer counts only
	dist := inv.VCenter.VMs.DistributionByComplexity
	assert.Equal(t, 1, dist["1"])
	assert.Equal(t, 1, dist["2"])
	assert.Equal(t, 1, dist["0"])

	// Cluster filter: only cluster-a contains vm-1 and vm-2; vm-3 (cluster-b) must be excluded.
	clusterEnriched, err := parser.ComplexityDistribution(ctx, Filters{Cluster: "cluster-a"})
	require.NoError(t, err)
	assert.Contains(t, clusterEnriched, "1")
	assert.Contains(t, clusterEnriched, "2")
	assert.NotContains(t, clusterEnriched, "0")
	assert.Equal(t, 1, clusterEnriched["1"].VMCount)
	assert.Equal(t, 1, clusterEnriched["2"].VMCount)
}

// TestBuildInventory_DiskSizeTiers verifies that DiskSizeTiers uses new 8-bucket GiB labels
// and DiskComplexityTiers uses the 4-bucket TiB labels, and that no old 4-bucket TB labels appear.
func TestBuildInventory_DiskSizeTiers(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}
	vDiskHeaders := []string{
		"VM ID", "Disk Key", "Unit #", "Path", "Disk Path", "Capacity MiB",
		"Sharing mode", "Raw", "Shared Bus", "Disk Mode", "Disk UUID",
		"Thin", "Controller", "Label", "SCSI Unit #",
	}
	// vm-001 gets a small disk (~50 GiB) → falls into "0-100GiB" display tier and "0-10TiB" complexity tier
	// vm-002 gets a small disk (~50 GiB) → same
	disks := []map[string]string{
		{"VM ID": "vm-001", "Disk Key": "2000", "Unit #": "0", "Path": "[ds1] vm-1/disk.vmdk", "Capacity MiB": "51200", "Sharing mode": "false"},
		{"VM ID": "vm-002", "Disk Key": "2001", "Unit #": "0", "Path": "[ds1] vm-2/disk.vmdk", "Capacity MiB": "51200", "Sharing mode": "false"},
	}

	tmpFile := createTestExcel(t, append(defaultStandardSheets(vms, hosts), NewExcelSheet("vDisk", vDiskHeaders, disks))...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, inv.VCenter)

	diskSizeTiers := inv.VCenter.VMs.DiskSizeTiers
	diskComplexityTiers := inv.VCenter.VMs.DiskComplexityTiers

	// DiskSizeTiers should use new 8-bucket GiB/TiB display labels — not old TB labels
	oldLabels := []string{"Easy (0-10TB)", "Medium (10-20TB)", "Hard (20-50TB)", "White Glove (>50TB)"}
	for _, old := range oldLabels {
		assert.NotContains(t, diskSizeTiers, old, "DiskSizeTiers must not contain old label %q", old)
	}

	// Both VMs have ~50 GiB disks → should appear in "0-100GiB" bucket
	assert.Contains(t, diskSizeTiers, "0-100GiB", "DiskSizeTiers should have new GiB label '0-100GiB'")
	assert.Equal(t, 2, diskSizeTiers["0-100GiB"].VMCount, "Both VMs should be in '0-100GiB' tier")

	// DiskComplexityTiers should use 4-bucket TiB labels
	assert.Contains(t, diskComplexityTiers, "0-10TiB", "DiskComplexityTiers should have '0-10TiB' label")
	assert.Equal(t, 2, diskComplexityTiers["0-10TiB"].VMCount, "Both VMs should be in '0-10TiB' complexity tier")
}

// TestPopulateComplexityQuery_ContainsExpectedWhenClauses verifies that
// PopulateComplexityQuery produces SQL containing a representative sample of
// the WHEN clauses derived from the ComplexityMatrix.
func TestPopulateComplexityQuery_ContainsExpectedWhenClauses(t *testing.T) {
	b := NewBuilder()
	sql, err := b.PopulateComplexityQuery()
	require.NoError(t, err)
	require.NotEmpty(t, sql)

	// Representative WHEN clauses — one from each "corner" of the matrix.
	expectedClauses := []string{
		"o.os_level = 'easy' AND dl.disk_level = 'easy' THEN 1",
		"o.os_level = 'database' AND dl.disk_level = 'whiteglove' THEN 4",
		"o.os_level = 'unsupported' AND dl.disk_level = 'easy' THEN 0",
		"o.os_level = 'medium' AND dl.disk_level = 'hard' THEN 3",
		"o.os_level = 'hard' AND dl.disk_level = 'medium' THEN 2",
	}
	for _, clause := range expectedClauses {
		assert.Contains(t, sql, clause, "SQL should contain WHEN clause: %s", clause)
	}
}

// TestPopulateComplexityQuery_IsDeterministic verifies that calling
// PopulateComplexityQuery twice produces identical SQL output.
func TestPopulateComplexityQuery_IsDeterministic(t *testing.T) {
	b := NewBuilder()
	sql1, err1 := b.PopulateComplexityQuery()
	sql2, err2 := b.PopulateComplexityQuery()

	require.NoError(t, err1)
	require.NoError(t, err2)
	assert.Equal(t, sql1, sql2, "PopulateComplexityQuery output must be deterministic")
}

// TestVMs_MigrationExcluded verifies that the migration_excluded field:
// 1. Defaults to false for RVTools-ingested VMs
// 2. Can be updated via SQL and is properly returned in the VM model
func TestVMs_MigrationExcluded(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	// Verify all VMs default to migration_excluded=false (RVTools behavior)
	vmsOut, err := parser.VMs(ctx, Filters{}, Options{})
	require.NoError(t, err)
	require.Len(t, vmsOut, 3)

	for _, vm := range vmsOut {
		assert.False(t, vm.MigrationExcluded, "RVTools-ingested VMs should default to migration_excluded=false")
	}

	// Simulate agent updating exclusion status via SQL (how the agent will use this)
	_, err = parser.db.ExecContext(ctx, `UPDATE vinfo SET "migration_excluded" = true WHERE "VM ID" = 'vm-001'`)
	require.NoError(t, err)

	// Verify the update is reflected in VM query
	vmsOut, err = parser.VMs(ctx, Filters{}, Options{})
	require.NoError(t, err)

	vmMap := make(map[string]models.VM)
	for _, vm := range vmsOut {
		vmMap[vm.ID] = vm
	}

	assert.True(t, vmMap["vm-001"].MigrationExcluded, "Updated VM should have migration_excluded=true")
	assert.False(t, vmMap["vm-002"].MigrationExcluded, "Non-updated VM should remain migration_excluded=false")
	assert.False(t, vmMap["vm-003"].MigrationExcluded, "Non-updated VM should remain migration_excluded=false")
}

// TestInventory_ExcludesMigrationExcludedVMs verifies that VMs marked with migration_excluded=true
// are completely filtered out from all inventory aggregations.
func TestInventory_ExcludesMigrationExcludedVMs(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	// Create 6 VMs with different characteristics
	vms := []map[string]string{
		// VMs to be included in inventory (migration_excluded=false)
		{"VM": "included-1", "VM ID": "inc-001", "VI SDK UUID": "uuid-inc-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1", "OS according to the VMware Tools": "Red Hat Enterprise Linux 8 (64-bit)"},
		{"VM": "included-2", "VM ID": "inc-002", "VI SDK UUID": "uuid-inc-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1", "OS according to the VMware Tools": "Red Hat Enterprise Linux 8 (64-bit)"},
		{"VM": "included-3", "VM ID": "inc-003", "VI SDK UUID": "uuid-inc-3", "Host": "esxi-host-1", "CPUs": "8", "Memory": "16384", "Powerstate": "poweredOff", "Cluster": "cluster1", "Datacenter": "dc1", "OS according to the VMware Tools": "CentOS 7 (64-bit)"},

		// VMs to be excluded from inventory (migration_excluded=true)
		{"VM": "excluded-1", "VM ID": "exc-001", "VI SDK UUID": "uuid-exc-1", "Host": "esxi-host-1", "CPUs": "16", "Memory": "65536", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1", "OS according to the VMware Tools": "Red Hat Enterprise Linux 8 (64-bit)"},
		{"VM": "excluded-2", "VM ID": "exc-002", "VI SDK UUID": "uuid-exc-2", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1", "OS according to the VMware Tools": "Windows Server 2019 (64-bit)"},
		{"VM": "excluded-3", "VM ID": "exc-003", "VI SDK UUID": "uuid-exc-3", "Host": "esxi-host-1", "CPUs": "2", "Memory": "2048", "Powerstate": "poweredOff", "Cluster": "cluster1", "Datacenter": "dc1", "OS according to the VMware Tools": "CentOS 7 (64-bit)"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "64", "# CPU": "4", "Object ID": "host-001", "# Memory": "262144", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	// Mark 3 VMs as migration_excluded
	_, err = parser.db.ExecContext(ctx, `UPDATE vinfo SET "migration_excluded" = true WHERE "VM ID" IN ('exc-001', 'exc-002', 'exc-003')`)
	require.NoError(t, err)

	// Build inventory
	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Verify VM counts exclude the 3 excluded VMs
	assert.Equal(t, 3, inv.VCenter.VMs.Total, "TotalVMs should only count non-excluded VMs")

	// Verify power state counts exclude excluded VMs
	assert.Equal(t, 2, inv.VCenter.VMs.PowerStates["poweredOn"], "poweredOn count should exclude excluded VMs")
	assert.Equal(t, 1, inv.VCenter.VMs.PowerStates["poweredOff"], "poweredOff count should exclude excluded VMs")

	// Verify OS distribution excludes excluded VMs
	assert.Equal(t, 2, inv.VCenter.VMs.OSInfo["Red Hat Enterprise Linux 8 (64-bit)"].Count, "RHEL 8 count should exclude excluded VMs")
	assert.Equal(t, inventory.MTVStatusGreen, inv.VCenter.VMs.OSInfo["Red Hat Enterprise Linux 8 (64-bit)"].MTVStatus)
	assert.Empty(t, inv.VCenter.VMs.OSInfo["CentOS 7 (64-bit)"].MTVStatus)
	assert.Equal(t, 1, inv.VCenter.VMs.OSInfo["CentOS 7 (64-bit)"].Count, "CentOS 7 count should exclude excluded VMs")
	assert.NotContains(t, inv.VCenter.VMs.OSInfo, "Windows Server 2019 (64-bit)", "Windows should not appear as all Windows VMs are excluded")

	// Verify CPU tier distribution excludes excluded VMs
	// Included VMs: included-1 (4 CPUs), included-2 (2 CPUs), included-3 (8 CPUs)
	assert.Equal(t, 2, inv.VCenter.VMs.DistributionByCPUTier["0-4"], "CPU tier 0-4 should count 2 included VMs (2 and 4 CPUs)")
	assert.Equal(t, 1, inv.VCenter.VMs.DistributionByCPUTier["5-8"], "CPU tier 5-8 should count 1 included VM (8 CPUs)")
	assert.Equal(t, 0, inv.VCenter.VMs.DistributionByCPUTier["9-16"], "CPU tier 9-16 should be 0 as the only VM in this tier (16 CPUs) is excluded")

	// Verify memory tier distribution excludes excluded VMs
	// Included VMs: included-1 (8 GB), included-2 (4 GB), included-3 (16 GB)
	assert.Equal(t, 1, inv.VCenter.VMs.DistributionByMemoryTier["0-4"], "Memory tier 0-4 should count 1 included VM (4 GB)")
	assert.Equal(t, 2, inv.VCenter.VMs.DistributionByMemoryTier["5-16"], "Memory tier 5-16 should count 2 included VMs (8 GB and 16 GB)")
	assert.Equal(t, 0, inv.VCenter.VMs.DistributionByMemoryTier["65-128"], "Memory tier 65-128 should be 0 as the only VM in this tier (64 GB) is excluded")

	// Verify resource totals exclude excluded VMs
	// Included VMs: 4 + 2 + 8 = 14 CPUs, 8 + 4 + 16 = 28 GB RAM
	assert.Equal(t, 14, inv.VCenter.VMs.CPUCores.Total, "TotalCPUCores should exclude excluded VMs")
	assert.Equal(t, 28, inv.VCenter.VMs.RamGB.Total, "TotalRAMGb should exclude excluded VMs")
}

func TestBuildInventory_VMListFilter(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-001", "VM ID": "vm-001", "Powerstate": "poweredOn", "CPUs": "4", "Memory": "8192", "Cluster": "Cluster-A", "Datacenter": "DC1", "OS according to the configuration file": "CentOS 7 (64-bit)", "Total disk capacity MiB": "100000", "In Use MiB": "50000"},
		{"VM": "vm-002", "VM ID": "vm-002", "Powerstate": "poweredOn", "CPUs": "2", "Memory": "4096", "Cluster": "Cluster-A", "Datacenter": "DC1", "OS according to the configuration file": "Ubuntu 20.04 (64-bit)", "Total disk capacity MiB": "50000", "In Use MiB": "25000"},
		{"VM": "vm-003", "VM ID": "vm-003", "Powerstate": "poweredOn", "CPUs": "8", "Memory": "16384", "Cluster": "Cluster-B", "Datacenter": "DC1", "OS according to the configuration file": "Windows Server 2019 (64-bit)", "Total disk capacity MiB": "200000", "In Use MiB": "100000"},
		{"VM": "vm-004", "VM ID": "vm-004", "Powerstate": "poweredOff", "CPUs": "4", "Memory": "8192", "Cluster": "Cluster-B", "Datacenter": "DC1", "OS according to the configuration file": "CentOS 8 (64-bit)", "Total disk capacity MiB": "100000", "In Use MiB": "50000"},
		{"VM": "vm-005", "VM ID": "vm-005", "Powerstate": "poweredOn", "CPUs": "2", "Memory": "4096", "Cluster": "Cluster-A", "Datacenter": "DC1", "OS according to the configuration file": "Ubuntu 22.04 (64-bit)", "Total disk capacity MiB": "50000", "In Use MiB": "25000"},
	}
	for _, vm := range vms {
		vm["VI SDK UUID"] = "test-vcenter-uuid"
	}

	hosts := []map[string]string{
		{"Datacenter": "DC1", "Cluster": "Cluster-A", "# Cores": "16", "# CPU": "2", "Object ID": "host-001", "# Memory": "65536", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
		{"Datacenter": "DC1", "Cluster": "Cluster-B", "# Cores": "16", "# CPU": "2", "Object ID": "host-002", "# Memory": "65536", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
	}

	// Add vNetwork data to test network filtering
	// - vm-001 and vm-002 on "VM Network"
	// - vm-003 on "Storage Network"
	// - vm-004 on "VM Network"
	// - vm-005 on "Management Network"
	vnetwork := []map[string]string{
		{"VM ID": "vm-001", "Network": "VM Network", "Mac Address": "00:50:56:00:00:01", "Connected": "true", "NIC label": "Network adapter 1", "Adapter": "VMXNET3", "Switch": "vSwitch0", "Starts Connected": "true", "Type": "VirtualVmxnet3", "IPv4 Address": "", "IPv6 Address": "", "Cluster": "Cluster-A"},
		{"VM ID": "vm-002", "Network": "VM Network", "Mac Address": "00:50:56:00:00:02", "Connected": "true", "NIC label": "Network adapter 1", "Adapter": "VMXNET3", "Switch": "vSwitch0", "Starts Connected": "true", "Type": "VirtualVmxnet3", "IPv4 Address": "", "IPv6 Address": "", "Cluster": "Cluster-A"},
		{"VM ID": "vm-003", "Network": "Storage Network", "Mac Address": "00:50:56:00:00:03", "Connected": "true", "NIC label": "Network adapter 1", "Adapter": "VMXNET3", "Switch": "vSwitch1", "Starts Connected": "true", "Type": "VirtualVmxnet3", "IPv4 Address": "", "IPv6 Address": "", "Cluster": "Cluster-B"},
		{"VM ID": "vm-004", "Network": "VM Network", "Mac Address": "00:50:56:00:00:04", "Connected": "true", "NIC label": "Network adapter 1", "Adapter": "VMXNET3", "Switch": "vSwitch0", "Starts Connected": "true", "Type": "VirtualVmxnet3", "IPv4 Address": "", "IPv6 Address": "", "Cluster": "Cluster-B"},
		{"VM ID": "vm-005", "Network": "Management Network", "Mac Address": "00:50:56:00:00:05", "Connected": "true", "NIC label": "Network adapter 1", "Adapter": "VMXNET3", "Switch": "vSwitch2", "Starts Connected": "true", "Type": "VirtualVmxnet3", "IPv4 Address": "", "IPv6 Address": "", "Cluster": "Cluster-A"},
	}
	vnetworkHeaders := []string{"VM ID", "Network", "Mac Address", "NIC label", "Adapter", "Switch", "Connected", "Starts Connected", "Type", "IPv4 Address", "IPv6 Address", "Cluster"}

	// Add dvPort data (network ports) - this is what the Networks() query reads
	dvport := []map[string]string{
		{"Port": "VM Network", "VLAN": "100", "Switch": "vSwitch0", "VI SDK UUID": "test-vcenter-uuid"},
		{"Port": "Storage Network", "VLAN": "200", "Switch": "vSwitch1", "VI SDK UUID": "test-vcenter-uuid"},
		{"Port": "Management Network", "VLAN": "300", "Switch": "vSwitch2", "VI SDK UUID": "test-vcenter-uuid"},
	}
	dvportHeaders := []string{"Port", "VLAN", "Switch", "VI SDK UUID"}

	sheets := append(defaultStandardSheets(vms, hosts),
		NewExcelSheet("vNetwork", vnetworkHeaders, vnetwork),
		NewExcelSheet("dvPort", dvportHeaders, dvport))
	tmpFile := createTestExcel(t, sheets...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	// Test 1: Filter by specific VM list (vm-001, vm-003, vm-005)
	vmList := []string{"vm-001", "vm-003", "vm-005"}
	inv, err := parser.BuildInventory(ctx, vmList)
	require.NoError(t, err)

	// Verify total count includes only the 3 VMs in the list
	assert.Equal(t, 3, inv.VCenter.VMs.Total, "Total VMs should be 3 (filtered)")

	// Verify power state counts (vm-001: poweredOn, vm-003: poweredOn, vm-005: poweredOn)
	assert.Equal(t, 3, inv.VCenter.VMs.PowerStates["poweredOn"], "PoweredOn count should be 3")
	assert.Equal(t, 0, inv.VCenter.VMs.PowerStates["poweredOff"], "PoweredOff count should be 0 (vm-004 is filtered out)")

	// Verify OS distribution includes only filtered VMs
	assert.Equal(t, 1, inv.VCenter.VMs.OSInfo["CentOS 7 (64-bit)"].Count, "CentOS 7 count should be 1 (vm-001)")
	assert.Equal(t, 1, inv.VCenter.VMs.OSInfo["Windows Server 2019 (64-bit)"].Count, "Windows count should be 1 (vm-003)")
	assert.Equal(t, 1, inv.VCenter.VMs.OSInfo["Ubuntu 22.04 (64-bit)"].Count, "Ubuntu 22.04 count should be 1 (vm-005)")
	assert.NotContains(t, inv.VCenter.VMs.OSInfo, "Ubuntu 20.04 (64-bit)", "Ubuntu 20.04 should not appear (vm-002 filtered out)")
	assert.NotContains(t, inv.VCenter.VMs.OSInfo, "CentOS 8 (64-bit)", "CentOS 8 should not appear (vm-004 filtered out)")

	// Verify CPU totals: vm-001 (4) + vm-003 (8) + vm-005 (2) = 14
	assert.Equal(t, 14, inv.VCenter.VMs.CPUCores.Total, "Total CPUs should be 14")

	// Verify CPU tier distribution
	// vm-001: 4 CPUs -> "0-4", vm-003: 8 CPUs -> "5-8", vm-005: 2 CPUs -> "0-4"
	assert.Equal(t, 2, inv.VCenter.VMs.DistributionByCPUTier["0-4"], "CPU tier 0-4 should have 2 VMs (vm-001: 4, vm-005: 2)")
	assert.Equal(t, 1, inv.VCenter.VMs.DistributionByCPUTier["5-8"], "CPU tier 5-8 should have 1 VM (vm-003: 8)")

	// Verify memory totals: vm-001 (8 GB) + vm-003 (16 GB) + vm-005 (4 GB) = 28 GB
	assert.Equal(t, 28, inv.VCenter.VMs.RamGB.Total, "Total RAM should be 28 GB")

	// Verify per-cluster inventories also respect the VM list filter
	// Cluster-A should have vm-001 and vm-005 (2 VMs)
	// Cluster-B should have vm-003 (1 VM)
	var clusterACount, clusterBCount int
	for _, clusterInv := range inv.Clusters {
		total := clusterInv.VMs.Total
		switch total {
		case 2:
			clusterACount = total
		case 1:
			clusterBCount = total
		}
	}
	assert.Equal(t, 2, clusterACount, "Cluster-A should have 2 VMs")
	assert.Equal(t, 1, clusterBCount, "Cluster-B should have 1 VM")

	// Test 2: Empty VM list should include all VMs
	invAll, err := parser.BuildInventory(ctx, []string{})
	require.NoError(t, err)
	assert.Equal(t, 5, invAll.VCenter.VMs.Total, "Empty VM list should include all 5 VMs")

	// Test 3: Nil VM list should include all VMs (backward compatibility)
	invNil, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, 5, invNil.VCenter.VMs.Total, "Nil VM list should include all 5 VMs")

	// Test 4: Filter by single VM
	singleVM := []string{"vm-002"}
	invSingle, err := parser.BuildInventory(ctx, singleVM)
	require.NoError(t, err)
	assert.Equal(t, 1, invSingle.VCenter.VMs.Total, "Single VM filter should have 1 VM")
	assert.Equal(t, 1, invSingle.VCenter.VMs.OSInfo["Ubuntu 20.04 (64-bit)"].Count, "Should be vm-002")
	assert.Equal(t, 2, invSingle.VCenter.VMs.CPUCores.Total, "Should have 2 CPUs from vm-002")

	// Test 5: Filter by non-existent VMs should return 0 VMs
	nonExistent := []string{"vm-999", "vm-888"}
	invNone, err := parser.BuildInventory(ctx, nonExistent)
	require.NoError(t, err)
	assert.Equal(t, 0, invNone.VCenter.VMs.Total, "Non-existent VMs should result in 0 count")

	// Test 6: Verify networks are filtered - all networks should have VmsCount > 0
	// This validates the fix for networks with zero VMs being excluded from filtered inventories
	// Filter is: vm-001, vm-003, vm-005
	// Expected networks: VM Network (vm-001), Storage Network (vm-003), Management Network (vm-005)
	assert.Len(t, inv.VCenter.Infra.Networks, 3, "Filtered inventory should have 3 networks")

	networkCounts := make(map[string]int)
	for _, network := range inv.VCenter.Infra.Networks {
		networkCounts[network.Name] = network.VmsCount
		assert.Greater(t, network.VmsCount, 0,
			"Network %s in filtered inventory should have VmsCount > 0 (no zero-count networks allowed)",
			network.Name)
	}
	assert.Equal(t, 1, networkCounts["VM Network"], "VM Network should have 1 VM (vm-001)")
	assert.Equal(t, 1, networkCounts["Storage Network"], "Storage Network should have 1 VM (vm-003)")
	assert.Equal(t, 1, networkCounts["Management Network"], "Management Network should have 1 VM (vm-005)")

	for clusterID, clusterInv := range inv.Clusters {
		for _, network := range clusterInv.Infra.Networks {
			assert.Greater(t, network.VmsCount, 0,
				"Network %s in cluster %s filtered inventory should have VmsCount > 0",
				network.Name, clusterID)
		}
	}
}

// TestBuildInventory_ClusterFeatures tests that cluster features including DrsEnabled
// are properly parsed from vCluster sheet and populated in the inventory.
func TestBuildInventory_ClusterFeatures(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster-drs-enabled", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-2", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster-drs-disabled", "Datacenter": "dc1"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-3", "CPUs": "8", "Memory": "16384", "Powerstate": "poweredOn", "Cluster": "cluster-no-drs-data", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster-drs-enabled", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
		{"Datacenter": "dc1", "Cluster": "cluster-drs-disabled", "# Cores": "16", "# CPU": "2", "Object ID": "host-002", "# Memory": "65536", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-2", "Config status": "green"},
		{"Datacenter": "dc1", "Cluster": "cluster-no-drs-data", "# Cores": "12", "# CPU": "2", "Object ID": "host-003", "# Memory": "49152", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-3", "Config status": "green"},
	}

	// Custom vCluster data with specific DRS and HA settings
	vClustersRows := []map[string]string{
		{"Name": "cluster-drs-enabled", "Object ID": "domain-c1", "DRS enabled": "true", "DRS default VM behavior": "fullyAutomated", "HA enabled": "true"},
		{"Name": "cluster-drs-disabled", "Object ID": "domain-c2", "DRS enabled": "false", "HA enabled": "false"},
		{"Name": "cluster-no-drs-data", "Object ID": "domain-c3", "DRS enabled": "", "HA enabled": ""}, // Empty values should default to false
	}

	vDatastoreRows := []map[string]string{
		{"Hosts": "esxi-host-1", "Address": "10.0.0.1", "Name": "datastore1", "Object ID": "datastore-001", "Free MiB": "524288", "MHA": "false", "Capacity MiB": "1048576", "Type": "VMFS"},
	}

	sheets := []ExcelSheet{
		NewExcelSheet("vInfo", vInfoHeaders, vms),
		NewExcelSheet("vHost", vHostHeaders, hosts),
		NewExcelSheet("vDatastore", vDatastoreHeaders, vDatastoreRows),
		NewExcelSheet("vCluster", vClusterHeaders, vClustersRows),
	}
	tmpFile := createTestExcel(t, sheets...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Should have 3 clusters
	assert.Len(t, inv.Clusters, 3)

	// Find each cluster and verify their DRS settings
	var drsEnabledCluster, drsDisabledCluster, noDrsDataCluster *inventory.InventoryData
	for clusterID, cluster := range inv.Clusters {
		switch clusterID {
		case "domain-c1": // cluster-drs-enabled
			drsEnabledCluster = &cluster
		case "domain-c2": // cluster-drs-disabled
			drsDisabledCluster = &cluster
		case "domain-c3": // cluster-no-drs-data
			noDrsDataCluster = &cluster
		}
	}

	// Verify cluster with DRS enabled
	require.NotNil(t, drsEnabledCluster, "Should find cluster-drs-enabled")
	require.NotNil(t, drsEnabledCluster.ClusterFeatures, "cluster-drs-enabled should have cluster features")
	require.NotNil(t, drsEnabledCluster.ClusterFeatures.DrsEnabled, "cluster-drs-enabled should have DrsEnabled set")
	assert.True(t, *drsEnabledCluster.ClusterFeatures.DrsEnabled, "cluster-drs-enabled should have DRS enabled")
	require.NotNil(t, drsEnabledCluster.ClusterFeatures.DrsMode, "cluster-drs-enabled should have DrsMode set")
	assert.Equal(t, "fullyAutomated", *drsEnabledCluster.ClusterFeatures.DrsMode, "cluster-drs-enabled should carry DRS default VM behavior")

	// Verify cluster with DRS disabled
	require.NotNil(t, drsDisabledCluster, "Should find cluster-drs-disabled")
	require.NotNil(t, drsDisabledCluster.ClusterFeatures, "cluster-drs-disabled should have cluster features")
	require.NotNil(t, drsDisabledCluster.ClusterFeatures.DrsEnabled, "cluster-drs-disabled should have DrsEnabled set")
	assert.False(t, *drsDisabledCluster.ClusterFeatures.DrsEnabled, "cluster-drs-disabled should have DRS disabled")

	// Verify cluster with missing DRS data (should default to false)
	require.NotNil(t, noDrsDataCluster, "Should find cluster-no-drs-data")
	require.NotNil(t, noDrsDataCluster.ClusterFeatures, "cluster-no-drs-data should have cluster features")
	require.NotNil(t, noDrsDataCluster.ClusterFeatures.DrsEnabled, "cluster-no-drs-data should have DrsEnabled set")
	assert.False(t, *noDrsDataCluster.ClusterFeatures.DrsEnabled, "cluster-no-drs-data should default to DRS disabled")

	// Verify cluster with HA enabled
	require.NotNil(t, drsEnabledCluster.ClusterFeatures.HaEnabled, "cluster-drs-enabled should have HaEnabled set")
	assert.True(t, *drsEnabledCluster.ClusterFeatures.HaEnabled, "cluster-drs-enabled should have HA enabled")

	// Verify cluster with HA disabled
	require.NotNil(t, drsDisabledCluster.ClusterFeatures.HaEnabled, "cluster-drs-disabled should have HaEnabled set")
	assert.False(t, *drsDisabledCluster.ClusterFeatures.HaEnabled, "cluster-drs-disabled should have HA disabled")

	// Verify cluster with missing HA data (should default to false)
	require.NotNil(t, noDrsDataCluster.ClusterFeatures.HaEnabled, "cluster-no-drs-data should have HaEnabled set")
	assert.False(t, *noDrsDataCluster.ClusterFeatures.HaEnabled, "cluster-no-drs-data should default to HA disabled")
}

// TestBuildInventory_ClusterFeaturesFlexibleParsing tests that the DRS parsing
// handles various input formats correctly.
func TestBuildInventory_ClusterFeaturesFlexibleParsing(t *testing.T) {
	testCases := []struct {
		name            string
		drsValue        string
		expectedEnabled bool
	}{
		{"true lowercase", "true", true},
		{"TRUE uppercase", "TRUE", true},
		{"True mixed case", "True", true},
		{"1 numeric", "1", true},
		{"yes lowercase", "yes", true},
		{"YES uppercase", "YES", true},
		{"enabled lowercase", "enabled", true},
		{"ENABLED uppercase", "ENABLED", true},
		{"false lowercase", "false", false},
		{"FALSE uppercase", "FALSE", false},
		{"0 numeric", "0", false},
		{"no lowercase", "no", false},
		{"disabled", "disabled", false},
		{"empty string", "", false},
		{"whitespace only", "   ", false},
		{"random text", "random", false},
		{"null-like", "null", false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()

			vms := []map[string]string{
				{"VM": "test-vm", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "test-cluster", "Datacenter": "dc1"},
			}
			hosts := []map[string]string{
				{"Datacenter": "dc1", "Cluster": "test-cluster", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
			}
			vClustersRows := []map[string]string{
				{"Name": "test-cluster", "Object ID": "domain-c1", "DRS enabled": tc.drsValue},
			}
			vDatastoreRows := []map[string]string{
				{"Hosts": "esxi-host-1", "Address": "10.0.0.1", "Name": "datastore1", "Object ID": "datastore-001", "Free MiB": "524288", "MHA": "false", "Capacity MiB": "1048576", "Type": "VMFS"},
			}

			sheets := []ExcelSheet{
				NewExcelSheet("vInfo", vInfoHeaders, vms),
				NewExcelSheet("vHost", vHostHeaders, hosts),
				NewExcelSheet("vDatastore", vDatastoreHeaders, vDatastoreRows),
				NewExcelSheet("vCluster", vClusterHeaders, vClustersRows),
			}
			tmpFile := createTestExcel(t, sheets...)

			ctx := context.Background()
			_, err := parser.IngestRvTools(ctx, tmpFile)
			require.NoError(t, err)

			inv, err := parser.BuildInventory(ctx, nil)
			require.NoError(t, err)

			// Should have 1 cluster
			require.Len(t, inv.Clusters, 1)

			// Find the cluster and verify DRS setting
			var testCluster *inventory.InventoryData
			for clusterID, cluster := range inv.Clusters {
				if clusterID == "domain-c1" { // test-cluster
					testCluster = &cluster
					break
				}
			}

			require.NotNil(t, testCluster, "Should find test-cluster")
			require.NotNil(t, testCluster.ClusterFeatures, "test-cluster should have cluster features")
			require.NotNil(t, testCluster.ClusterFeatures.DrsEnabled, "test-cluster should have DrsEnabled set")
			assert.Equal(t, tc.expectedEnabled, *testCluster.ClusterFeatures.DrsEnabled, "DRS setting should match expected value for input: %q", tc.drsValue)
		})
	}
}

// TestBuildInventory_BackwardCompatibility_NoClusterFeatures tests that the system
// works correctly when cluster features (vCluster sheet) don't exist at all.
// This ensures backward compatibility with older RVTools exports.
func TestBuildInventory_BackwardCompatibility_NoClusterFeatures(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "test-cluster", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "test-cluster", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "test-cluster", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}
	vDatastoreRows := []map[string]string{
		{"Hosts": "esxi-host-1", "Address": "10.0.0.1", "Name": "datastore1", "Object ID": "datastore-001", "Free MiB": "524288", "MHA": "false", "Capacity MiB": "1048576", "Type": "VMFS"},
	}

	// Create sheets WITHOUT vCluster for backward compatibility test
	sheets := []ExcelSheet{
		NewExcelSheet("vInfo", vInfoHeaders, vms),
		NewExcelSheet("vHost", vHostHeaders, hosts),
		NewExcelSheet("vDatastore", vDatastoreHeaders, vDatastoreRows),
		// NOTE: No vCluster sheet here - this tests backward compatibility
	}
	tmpFile := createTestExcel(t, sheets...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	// Should have 1 cluster (generated from VM cluster assignments)
	require.Len(t, inv.Clusters, 1)

	// Find the cluster
	var testCluster *inventory.InventoryData
	for clusterID, cluster := range inv.Clusters {
		t.Logf("Found cluster ID: %s", clusterID)
		testCluster = &cluster
		break
	}

	require.NotNil(t, testCluster, "Should find cluster")

	// Cluster should exist but ClusterFeatures should be nil for backward compatibility
	assert.Nil(t, testCluster.ClusterFeatures, "ClusterFeatures should be nil when vCluster sheet is missing (backward compatibility)")

	// But VM and Infra data should still be populated
	assert.Equal(t, 2, testCluster.VMs.Total, "VMs should be counted correctly")
	assert.NotEmpty(t, testCluster.Infra.Hosts, "Hosts should be populated")
}

func buildSiocDatastore(name, objectID, enabled, threshold, mode, percent string) map[string]string {
	return map[string]string{
		"Hosts":                           "esxi-host-1",
		"Address":                         "10.0.0.1",
		"Name":                            name,
		"Object ID":                       objectID,
		"Free MiB":                        "524288",
		"MHA":                             "false",
		"Capacity MiB":                    "1048576",
		"Type":                            "VMFS",
		"SIOC Enabled":                    enabled,
		"SIOC Congestion Threshold":       threshold,
		"SIOC Congestion Threshold Mode":  mode,
		"SIOC Percent Of Peak Throughput": percent,
	}
}

func TestBuildInventory_VsanSnapshotSupport(t *testing.T) {
	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}
	clustersRows := []map[string]string{{"Name": "cluster1", "Object ID": "domain-c1"}}

	tests := []struct {
		name                        string
		datastoreType               string
		expectedVsanSnapshotSupport bool
	}{
		{name: "vSAN datastore", datastoreType: "VSAN", expectedVsanSnapshotSupport: true},
		{name: "vSAN datastore with whitespace", datastoreType: " vSaN ", expectedVsanSnapshotSupport: true},
		{name: "non-vSAN datastore", datastoreType: "VMFS", expectedVsanSnapshotSupport: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()

			datastore := buildSiocDatastore("test-datastore", "datastore-001", "false", "30", "automatic", "90")
			datastore["Type"] = tt.datastoreType

			sheets := []ExcelSheet{
				NewExcelSheet("vInfo", vInfoHeaders, vms),
				NewExcelSheet("vHost", vHostHeaders, hosts),
				NewExcelSheet("vDatastore", vDatastoreHeaders, []map[string]string{datastore}),
				NewExcelSheet("vCluster", vClusterHeaders, clustersRows),
			}

			ctx := context.Background()
			_, err := parser.IngestRvTools(ctx, createTestExcel(t, sheets...))
			require.NoError(t, err)

			inv, err := parser.BuildInventory(ctx, nil)
			require.NoError(t, err)
			require.Len(t, inv.VCenter.Infra.Datastores, 1)
			assert.Equal(t, tt.expectedVsanSnapshotSupport, inv.VCenter.Infra.Datastores[0].VsanSnapshotSupport)
		})
	}
}

// TestBuildInventory_StorageIoConfiguration verifies that SIOC fields are correctly
// populated in the inventory datastores, both when explicit SIOC values are provided
// and when SIOC columns are missing (defaults should apply).
func TestBuildInventory_StorageIoConfiguration(t *testing.T) {
	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}
	clustersRows := []map[string]string{{"Name": "cluster1", "Object ID": "domain-c1"}}

	t.Run("explicit SIOC values", func(t *testing.T) {
		parser, _, cleanup := setupTestParser(t, &testValidator{})
		defer cleanup()

		datastoreRows := []map[string]string{
			buildSiocDatastore("ds-sioc-on", "datastore-001", "true", "50", "manual", "80"),
			func() map[string]string {
				ds := buildSiocDatastore("ds-sioc-off", "datastore-002", "false", "30", "automatic", "90")
				ds["Free MiB"] = "262144"
				ds["Capacity MiB"] = "524288"
				ds["Type"] = "NFS"
				return ds
			}(),
		}

		sheets := []ExcelSheet{
			NewExcelSheet("vInfo", vInfoHeaders, vms),
			NewExcelSheet("vHost", vHostHeaders, hosts),
			NewExcelSheet("vDatastore", vDatastoreHeaders, datastoreRows),
			NewExcelSheet("vCluster", vClusterHeaders, clustersRows),
		}
		tmpFile := createTestExcel(t, sheets...)

		ctx := context.Background()
		_, err := parser.IngestRvTools(ctx, tmpFile)
		require.NoError(t, err)

		inv, err := parser.BuildInventory(ctx, nil)
		require.NoError(t, err)

		require.Len(t, inv.VCenter.Infra.Datastores, 2, "should have 2 datastores")

		// Build a map by datastore ID for easier assertion
		dsMap := make(map[string]inventory.Datastore)
		for _, ds := range inv.VCenter.Infra.Datastores {
			dsMap[ds.DiskId] = ds
		}

		// Datastore with SIOC enabled (diskId is the datastore Name)
		dsOn, ok := dsMap["ds-sioc-on"]
		require.True(t, ok, "ds-sioc-on should exist")
		require.NotNil(t, dsOn.StorageIoConfiguration, "StorageIoConfiguration should be populated")
		assert.True(t, dsOn.StorageIoConfiguration.Enabled, "SIOC should be enabled")
		assert.Equal(t, 50, dsOn.StorageIoConfiguration.CongestionThreshold, "Congestion threshold should be 50")
		assert.Equal(t, "manual", dsOn.StorageIoConfiguration.CongestionThresholdMode, "Congestion threshold mode should be manual")
		assert.Equal(t, 80, dsOn.StorageIoConfiguration.PercentOfPeakThroughput, "Percent of peak throughput should be 80")

		// Datastore with SIOC disabled (diskId is the datastore Name)
		dsOff, ok := dsMap["ds-sioc-off"]
		require.True(t, ok, "ds-sioc-off should exist")
		require.NotNil(t, dsOff.StorageIoConfiguration, "StorageIoConfiguration should be populated")
		assert.False(t, dsOff.StorageIoConfiguration.Enabled, "SIOC should be disabled")
		assert.Equal(t, 30, dsOff.StorageIoConfiguration.CongestionThreshold, "Congestion threshold should be 30")
		assert.Equal(t, "automatic", dsOff.StorageIoConfiguration.CongestionThresholdMode, "Congestion threshold mode should be automatic")
		assert.Equal(t, 90, dsOff.StorageIoConfiguration.PercentOfPeakThroughput, "Percent of peak throughput should be 90")
	})

	t.Run("missing SIOC columns default gracefully", func(t *testing.T) {
		parser, _, cleanup := setupTestParser(t, &testValidator{})
		defer cleanup()

		// vDatastore headers WITHOUT any SIOC columns
		noSiocHeaders := []string{"Hosts", "Address", "Name", "Object ID", "Free MiB", "MHA", "Capacity MiB", "Type"}
		datastoreRows := []map[string]string{
			{
				"Hosts":        "esxi-host-1",
				"Address":      "10.0.0.1",
				"Name":         "ds-no-sioc",
				"Object ID":    "datastore-010",
				"Free MiB":     "524288",
				"MHA":          "false",
				"Capacity MiB": "1048576",
				"Type":         "VMFS",
			},
		}

		sheets := []ExcelSheet{
			NewExcelSheet("vInfo", vInfoHeaders, vms),
			NewExcelSheet("vHost", vHostHeaders, hosts),
			NewExcelSheet("vDatastore", noSiocHeaders, datastoreRows),
			NewExcelSheet("vCluster", vClusterHeaders, clustersRows),
		}
		tmpFile := createTestExcel(t, sheets...)

		ctx := context.Background()
		_, err := parser.IngestRvTools(ctx, tmpFile)
		require.NoError(t, err)

		inv, err := parser.BuildInventory(ctx, nil)
		require.NoError(t, err)

		require.Len(t, inv.VCenter.Infra.Datastores, 1, "should have 1 datastore")
		ds := inv.VCenter.Infra.Datastores[0]

		require.NotNil(t, ds.StorageIoConfiguration, "StorageIoConfiguration should be populated even without SIOC columns")
		assert.False(t, ds.StorageIoConfiguration.Enabled, "SIOC should default to disabled")
		assert.Equal(t, 30, ds.StorageIoConfiguration.CongestionThreshold, "Congestion threshold should default to 30")
		assert.Equal(t, "automatic", ds.StorageIoConfiguration.CongestionThresholdMode, "Congestion threshold mode should default to automatic")
		assert.Equal(t, 90, ds.StorageIoConfiguration.PercentOfPeakThroughput, "Percent of peak throughput should default to 90")
	})
}

// TestSIOCCongestionThresholdModeNormalization specifically tests that the SQL CASE statement
// in ingest_rvtools.go.tmpl line 247 correctly normalizes SIOC congestion threshold mode values.
func TestSIOCCongestionThresholdModeNormalization(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "test-vm", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "4", "# CPU": "1", "Object ID": "host-001", "# Memory": "8192", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}
	clustersRows := []map[string]string{{"Name": "cluster1", "Object ID": "domain-c1"}}

	testCases := []struct {
		name           string
		inputMode      string
		expectedOutput string
	}{
		{"Manual capitalized", "Manual", "manual"},
		{"MANUAL uppercase", "MANUAL", "manual"},
		{"automatic already correct", "automatic", "automatic"},
		{"Automatic capitalized", "Automatic", "automatic"},
		{"empty string", "", "automatic"},
		{"invalid value", "invalid_value", "automatic"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() {
				ctx := context.Background()
				_, err := parser.db.ExecContext(ctx, `DELETE FROM vdatastore`)
				require.NoError(t, err, "Failed to clean up for test case: %s", tc.name)
			})

			// Create a datastore with the test mode value
			ds := buildSiocDatastore("test-datastore", "datastore-001", "true", "30", tc.inputMode, "90")
			ds["Free MiB"] = "1024"
			ds["Capacity MiB"] = "2048"
			datastoreRows := []map[string]string{ds}

			sheets := []ExcelSheet{
				NewExcelSheet("vInfo", vInfoHeaders, vms),
				NewExcelSheet("vHost", vHostHeaders, hosts),
				NewExcelSheet("vDatastore", vDatastoreHeaders, datastoreRows),
				NewExcelSheet("vCluster", vClusterHeaders, clustersRows),
			}
			tmpFile := createTestExcel(t, sheets...)

			ctx := context.Background()
			_, err := parser.IngestRvTools(ctx, tmpFile)
			require.NoError(t, err, "Failed to ingest RVTools data for test case: %s", tc.name)

			// Query the normalized value directly from the database
			var normalizedMode string
			err = parser.db.QueryRowContext(ctx, `SELECT "SIOC Congestion Threshold Mode" FROM vdatastore WHERE "Name" = 'test-datastore'`).Scan(&normalizedMode)
			require.NoError(t, err, "Failed to query normalized mode for test case: %s", tc.name)

			// Verify the normalization worked correctly
			assert.Equal(t, tc.expectedOutput, normalizedMode, "Test case '%s': input '%s'", tc.name, tc.inputMode)
		})
	}

	// Test case 7: null/missing column
	t.Run("null/missing column", func(t *testing.T) {
		// Create Excel without the SIOC Congestion Threshold Mode column
		datastoreHeadersWithoutMode := []string{"Hosts", "Address", "Name", "Object ID", "Free MiB", "MHA", "Capacity MiB", "Type", "SIOC Enabled", "SIOC Congestion Threshold", "SIOC Percent Of Peak Throughput"}
		datastoreRows := []map[string]string{
			{
				"Hosts":                           "esxi-host-1",
				"Address":                         "10.0.0.1",
				"Name":                            "test-datastore-null",
				"Object ID":                       "datastore-null",
				"Free MiB":                        "1024",
				"MHA":                             "false",
				"Capacity MiB":                    "2048",
				"Type":                            "VMFS",
				"SIOC Enabled":                    "true",
				"SIOC Congestion Threshold":       "30",
				"SIOC Percent Of Peak Throughput": "90",
			},
		}

		sheets := []ExcelSheet{
			NewExcelSheet("vInfo", vInfoHeaders, vms),
			NewExcelSheet("vHost", vHostHeaders, hosts),
			NewExcelSheet("vDatastore", datastoreHeadersWithoutMode, datastoreRows),
			NewExcelSheet("vCluster", vClusterHeaders, clustersRows),
		}
		tmpFile := createTestExcel(t, sheets...)

		ctx := context.Background()
		_, err := parser.IngestRvTools(ctx, tmpFile)
		require.NoError(t, err, "Failed to ingest RVTools data for null/missing column test")

		var normalizedMode string
		err = parser.db.QueryRowContext(ctx, `SELECT "SIOC Congestion Threshold Mode" FROM vdatastore WHERE "Name" = 'test-datastore-null'`).Scan(&normalizedMode)
		require.NoError(t, err, "Failed to query normalized mode for null/missing column test")

		assert.Equal(t, "automatic", normalizedMode, "Missing/null column should default to 'automatic'")
	})
}

func TestVCenterVersion(t *testing.T) {
	tests := []struct {
		name            string
		apiVersion      string
		expectedVersion string
	}{
		{
			name:            "valid version returned",
			apiVersion:      "8.0.3.0",
			expectedVersion: "8.0.3.0",
		},
		{
			name:            "different version format",
			apiVersion:      "7.0.1",
			expectedVersion: "7.0.1",
		},
		{
			name:            "empty version returns empty string",
			apiVersion:      "",
			expectedVersion: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()

			vms := []map[string]string{
				{"VM": "test-vm", "VM ID": "vm-001", "VI SDK UUID": "test-vcenter-uuid", "VI SDK API Version": tt.apiVersion, "Cluster": "cluster1", "Datacenter": "dc1"},
			}
			hosts := []map[string]string{
				{"Host": "test-host", "Cluster": "cluster1", "Datacenter": "dc1", "# Cores": "4", "# CPU": "1", "# Memory": "16384"},
			}

			tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

			ctx := context.Background()
			_, err := parser.IngestRvTools(ctx, tmpFile)
			require.NoError(t, err)

			version, err := parser.VCenterApiVersion(ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedVersion, version)

			inv, err := parser.BuildInventory(ctx, nil)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedVersion, inv.VCenterVersion)
		})
	}

	t.Run("no VMs returns empty string", func(t *testing.T) {
		parser, _, cleanup := setupTestParser(t, &testValidator{})
		defer cleanup()

		// Create Excel with no VMs
		vms := []map[string]string{}
		hosts := []map[string]string{}
		tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

		ctx := context.Background()
		_, err := parser.IngestRvTools(ctx, tmpFile)
		require.Error(t, err)
		var validation *SchemaValidationError
		require.ErrorAs(t, err, &validation)
		require.Equal(t, CodeNoVMs, validation.Result.Errors[0].Code)
		require.Equal(t, "No VMs found in vInfo sheet - cannot build inventory without VM data", validation.Result.Errors[0].Message)

		version, err := parser.VCenterApiVersion(ctx)
		require.NoError(t, err)
		assert.Equal(t, "", version)

		inv, err := parser.BuildInventory(ctx, nil)
		require.NoError(t, err)
		assert.Equal(t, "", inv.VCenterVersion)
	})
}

func TestBuildInventory_IssuesBreakdown(t *testing.T) {
	parser, _, cleanup := setupTestParser(t, &testMultiCategoryValidator{})
	defer cleanup()

	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-2", "VM ID": "vm-002", "VI SDK UUID": "uuid-2", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
		{"VM": "vm-3", "VM ID": "vm-003", "VI SDK UUID": "uuid-3", "Host": "esxi-host-1", "CPUs": "2", "Memory": "4096", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}

	tmpFile := createTestExcel(t, defaultStandardSheets(vms, hosts)...)

	ctx := context.Background()
	_, err := parser.IngestRvTools(ctx, tmpFile)
	require.NoError(t, err)

	inv, err := parser.BuildInventory(ctx, nil)
	require.NoError(t, err)

	breakdown := inv.VCenter.VMs.IssuesBreakdown

	// vm-001 has Critical, vm-002 does not → 1 VM with Critical
	assert.Equal(t, 1, breakdown.Critical)
	// vm-001 and vm-002 both have Warning → 2 VMs with Warning
	assert.Equal(t, 2, breakdown.Warning)
	// vm-002 has Information → 1 VM with Information
	assert.Equal(t, 1, breakdown.Information)
	// No VMs have Advisory or Error
	assert.Equal(t, 0, breakdown.Advisory)
	assert.Equal(t, 0, breakdown.Error)
}

func TestBuildInventory_VMotionSupport(t *testing.T) {
	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hosts := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green",
			"VMotion support": "true", "Storage VMotion support": "true"},
	}

	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	sheets := defaultStandardSheets(vms, hosts)
	filePath := createTestExcel(t, sheets...)
	_, err := parser.IngestRvTools(context.Background(), filePath)
	require.NoError(t, err)
	inv, err := parser.BuildInventory(context.Background(), nil)
	require.NoError(t, err)

	require.NotNil(t, inv.VCenter)
	require.NotEmpty(t, inv.VCenter.Infra.Hosts)
	host := inv.VCenter.Infra.Hosts[0]
	require.NotNil(t, host.VMotionSupported, "VMotion should not be nil")
	assert.True(t, *host.VMotionSupported, "VMotion should be true")
	require.NotNil(t, host.StorageVMotionSupported, "Storage VMotion should not be nil")
	assert.True(t, *host.StorageVMotionSupported, "Storage VMotion should be true")

	// Also check cluster-level
	require.Len(t, inv.Clusters, 1)
	for _, clusterData := range inv.Clusters {
		require.NotEmpty(t, clusterData.Infra.Hosts)
		clusterHost := clusterData.Infra.Hosts[0]
		require.NotNil(t, clusterHost.VMotionSupported)
		assert.True(t, *clusterHost.VMotionSupported)
		require.NotNil(t, clusterHost.StorageVMotionSupported)
		assert.True(t, *clusterHost.StorageVMotionSupported)
	}
}

func TestBuildInventory_VMotionSupport_DefaultWhenMissing(t *testing.T) {
	vms := []map[string]string{
		{"VM": "vm-1", "VM ID": "vm-001", "VI SDK UUID": "uuid-1", "Host": "esxi-host-1", "CPUs": "4", "Memory": "8192", "Powerstate": "poweredOn", "Cluster": "cluster1", "Datacenter": "dc1"},
	}
	hostsOld := []map[string]string{
		{"Datacenter": "dc1", "Cluster": "cluster1", "# Cores": "8", "# CPU": "2", "Object ID": "host-001", "# Memory": "32768", "Model": "ESXi", "Vendor": "VMware", "Host": "esxi-host-1", "Config status": "green"},
	}
	oldHeaders := []string{"Datacenter", "Cluster", "# Cores", "# CPU", "Object ID", "# Memory", "Model", "Vendor", "Host", "Config status"}

	parser, _, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()

	// Use old headers (without vMotion columns) to simulate old RVTools format
	vClustersRows := []map[string]string{{"Name": "cluster1", "Object ID": "domain-c1", "DRS enabled": "false"}}
	sheets := []ExcelSheet{
		NewExcelSheet("vInfo", vInfoHeaders, vms),
		NewExcelSheet("vHost", oldHeaders, hostsOld),
		NewExcelSheet("vDatastore", vDatastoreHeaders, []map[string]string{
			{"Hosts": "esxi-host-1", "Address": "10.0.0.1", "Name": "datastore1", "Object ID": "datastore-001", "Free MiB": "524288", "MHA": "false", "Capacity MiB": "1048576", "Type": "VMFS"},
		}),
		NewExcelSheet("vCluster", vClusterHeaders, vClustersRows),
	}
	filePath := createTestExcel(t, sheets...)
	_, err := parser.IngestRvTools(context.Background(), filePath)
	require.NoError(t, err)
	inv, err := parser.BuildInventory(context.Background(), nil)
	require.NoError(t, err)

	require.NotNil(t, inv.VCenter)
	require.NotEmpty(t, inv.VCenter.Infra.Hosts)
	host := inv.VCenter.Infra.Hosts[0]
	require.NotNil(t, host.VMotionSupported, "should not be nil when column missing")
	assert.False(t, *host.VMotionSupported, "should default to false when column missing")
	require.NotNil(t, host.StorageVMotionSupported, "should not be nil when column missing")
	assert.False(t, *host.StorageVMotionSupported, "should default to false when column missing")
}

func TestIngestRvTools_CollectionTime(t *testing.T) {
	want := time.Date(2026, 9, 20, 10, 30, 0, 0, time.UTC)
	tests := []struct {
		name       string
		sheet      string
		header     string
		values     []any
		styled     bool
		emptyIndex bool
		want       *time.Time
	}{
		{name: "Excel date", sheet: "vMetaData", values: []any{46285.4375}, want: &want},
		{name: "fractional Excel date", sheet: "vMetaData", values: []any{46285.437500001}, want: &want},
		{name: "styled Excel date", sheet: "vMetaData", values: []any{46285.4375}, styled: true, want: &want},
		{name: "RVTools text date", sheet: "vMetaData", values: []any{"2026/09/20 10:30:00"}, want: &want},
		{name: "unsupported dashed text", sheet: "vMetaData", values: []any{"2026-09-20 10:30:00"}},
		{name: "unsupported timezone offset", sheet: "vMetaData", values: []any{"2026-09-20T13:30:00+03:00"}},
		{name: "case insensitive header", sheet: "vMetaData", header: "XLSX creation datetime", values: []any{46285.4375}, want: &want},
		{name: "missing sheet"},
		{name: "missing header", sheet: "vMetaData", header: "Other metadata", values: []any{"4.7"}},
		{name: "empty cell", sheet: "vMetaData", values: []any{nil}},
		{name: "empty string", sheet: "vMetaData", values: []any{""}},
		{name: "VM placeholder", sheet: "vMetaData", values: []any{"VM"}},
		{name: "padded lowercase placeholder", sheet: "vMetaData", values: []any{" vm "}},
		{name: "empty shared-string index", sheet: "vMetaData", values: []any{"placeholder"}, emptyIndex: true},
		{name: "empty shared-string index before date", sheet: "vMetaData", values: []any{"placeholder", 46285.4375}, emptyIndex: true, want: &want},
		{name: "empty row before date", sheet: "vMetaData", values: []any{nil, 46285.4375}, want: &want},
		{name: "VM placeholder before date", sheet: "vMetaData", values: []any{"VM", 46285.4375}, want: &want},
		{name: "bad date", sheet: "vMetaData", values: []any{"not a date"}},
		{name: "ambiguous locale", sheet: "vMetaData", values: []any{"09/10/2026 10:30:00"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Make "VM" the first shared string, reproducing the XLSX reader's
			// empty-cell placeholder when a shared-string index is missing.
			filePath := createTestExcel(t, NewExcelSheet("vInfo",
				[]string{"VM", "VM ID", "Cluster", "VI SDK UUID"},
				[]map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "Cluster": "cluster1", "VI SDK UUID": "uuid-1"}}))
			f, err := excelize.OpenFile(filePath)
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			if tt.sheet != "" {
				_, err := f.NewSheet(tt.sheet)
				require.NoError(t, err)
				header := tt.header
				if header == "" {
					header = "xlsx creation datetime"
				}
				require.NoError(t, f.SetCellValue(tt.sheet, "A1", header))
				require.NoError(t, f.SetCellValue(tt.sheet, "B1", "RVTools version"))
				for i, value := range tt.values {
					cell := fmt.Sprintf("A%d", i+2)
					if value != nil {
						require.NoError(t, f.SetCellValue(tt.sheet, cell, value))
					}
					require.NoError(t, f.SetCellValue(tt.sheet, fmt.Sprintf("B%d", i+2), "4.8"))
					if tt.styled {
						style, err := f.NewStyle(&excelize.Style{NumFmt: 22})
						require.NoError(t, err)
						require.NoError(t, f.SetCellStyle(tt.sheet, cell, cell, style))
					}
				}
			}
			require.NoError(t, f.Save())
			if tt.emptyIndex {
				for id, name := range f.GetSheetMap() {
					if name == tt.sheet {
						clearSharedStringIndex(t, filePath, fmt.Sprintf("xl/worksheets/sheet%d.xml", id))
					}
				}
			}

			parser, db, cleanup := setupTestParser(t, nil)
			defer cleanup()
			// Collection time must not depend on the database session timezone.
			_, err = db.Exec("SET TimeZone = 'America/New_York'")
			require.NoError(t, err)
			result, err := parser.IngestRvTools(context.Background(), filePath)
			require.NoError(t, err)
			require.True(t, result.IsValid(), "Metadata must not reject valid inventory: %v", result.Errors)
			collectionTime, err := parser.CollectionTime(context.Background())
			require.NoError(t, err)
			require.Equal(t, tt.want, collectionTime)
			if tt.emptyIndex {
				var rawValue string
				require.NoError(t, db.QueryRow(`SELECT "xlsx creation datetime" FROM read_xlsx(?, sheet='vMetaData', header=true, all_varchar=true)`, filePath).Scan(&rawValue))
				require.Equal(t, "VM", rawValue, "The fixture must reproduce DuckDB's empty-cell placeholder")
			}
			// The same parser builds the inventory after the uploaded file is removed.
			require.NoError(t, os.Remove(filePath))
			inv, err := parser.BuildInventory(context.Background(), nil)
			require.NoError(t, err)
			require.Equal(t, 1, inv.VCenter.VMs.Total)
			require.Equal(t, tt.want, inv.CollectionTime)
			require.Equal(t, "uuid-1", inv.VCenterID)
			collectionTime, err = parser.CollectionTime(context.Background())
			require.NoError(t, err)
			require.Equal(t, tt.want, collectionTime)
		})
	}
}

func TestCollectionTime(t *testing.T) {
	want := time.Date(2026, 9, 20, 10, 30, 0, 0, time.UTC)
	later := want.Add(time.Hour)
	for _, tt := range []struct {
		name  string
		dates []*time.Time
		want  *time.Time
	}{
		{name: "no sources"},
		{name: "one known date", dates: []*time.Time{&want}, want: &want},
		{name: "same dates across sources", dates: []*time.Time{&want, &want}, want: &want},
		{name: "different dates across sources", dates: []*time.Time{&want, &later}, want: &want},
		{name: "oldest date last", dates: []*time.Time{&later, &want}, want: &want},
		{name: "unknown date", dates: []*time.Time{nil}},
		{name: "all dates unknown", dates: []*time.Time{nil, nil}},
		{name: "known and unknown dates", dates: []*time.Time{&want, nil}, want: &want},
		{name: "unknown date first", dates: []*time.Time{nil, &want}, want: &want},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, db, cleanup := setupTestParser(t, nil)
			defer cleanup()
			for _, date := range tt.dates {
				_, err := db.Exec(`INSERT INTO about ("CollectionTime") VALUES (?)`, date)
				require.NoError(t, err)
			}
			got, err := New(db, nil).CollectionTime(context.Background())
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
	t.Run("older collection database", func(t *testing.T) {
		_, db, cleanup := setupTestParser(t, nil)
		defer cleanup()
		_, err := db.Exec(`ALTER TABLE about DROP COLUMN "CollectionTime"`)
		require.NoError(t, err)
		inv, err := New(db, nil).BuildInventory(context.Background(), nil)
		require.NoError(t, err)
		require.Nil(t, inv.CollectionTime)
	})
	t.Run("context cancellation is returned", func(t *testing.T) {
		parser, _, cleanup := setupTestParser(t, nil)
		defer cleanup()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := parser.CollectionTime(ctx)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestCollectionTime_PersistsAfterReopening(t *testing.T) {
	filePath := createTestExcel(t,
		NewExcelSheet("vInfo", []string{"VM", "VM ID", "Cluster", "VI SDK UUID"},
			[]map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "Cluster": "cluster1", "VI SDK UUID": "uuid-1"}}),
		NewExcelSheet("vMetaData", []string{"xlsx creation datetime"},
			[]map[string]string{{"xlsx creation datetime": "46285.4375"}}))
	databasePath := filepath.Join(t.TempDir(), "collection.duckdb")
	db, err := sql.Open("duckdb", databasePath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	parser := New(db, nil)
	require.NoError(t, parser.Init())
	result, err := parser.IngestRvTools(context.Background(), filePath)
	require.NoError(t, err)
	require.True(t, result.IsValid())
	require.NoError(t, os.Remove(filePath))
	require.NoError(t, db.Close())

	reopened, err := sql.Open("duckdb", databasePath)
	require.NoError(t, err)
	defer func() { _ = reopened.Close() }()
	want := time.Date(2026, 9, 20, 10, 30, 0, 0, time.UTC)
	for _, vmIDs := range [][]string{nil, {"vm-001"}} {
		inv, err := New(reopened, nil).BuildInventory(context.Background(), vmIDs)
		require.NoError(t, err)
		require.Equal(t, &want, inv.CollectionTime)
	}
}

func TestIngestRvTools_CollectionTimeAcrossConnections(t *testing.T) {
	filePath := createTestExcel(t,
		NewExcelSheet("vInfo", []string{"VM", "VM ID", "Cluster", "VI SDK UUID", "Annotation", "Owner", "Datacenter"},
			[]map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "Cluster": "cluster1", "VI SDK UUID": "uuid-1", "Owner": "Finance", "Datacenter": "dc1"}}),
		NewExcelSheet("vMetaData", []string{"xlsx creation datetime"},
			[]map[string]string{{"xlsx creation datetime": "46285.4375"}}))
	db, err := sql.Open("duckdb", filepath.Join(t.TempDir(), "collection.duckdb"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	// Close each connection after use so ingestion cannot rely on session state.
	db.SetMaxIdleConns(0)
	parser := New(store.NewQueryInterceptor(db), nil)
	require.NoError(t, parser.Init())
	result, err := parser.IngestRvTools(context.Background(), filePath)
	require.NoError(t, err)
	require.True(t, result.IsValid())
	inv, err := parser.BuildInventory(context.Background(), nil)
	require.NoError(t, err)
	want := time.Date(2026, 9, 20, 10, 30, 0, 0, time.UTC)
	require.Equal(t, &want, inv.CollectionTime)
	require.Equal(t, "uuid-1", inv.VCenterID)
	require.Equal(t, map[string][]string{"Owner": {"Finance"}}, storedMetadata(t, parser.db, "vm-001"))
}

func TestIngestRvTools_CollectionTimeAcrossFiles(t *testing.T) {
	want := time.Date(2026, 9, 20, 10, 30, 0, 0, time.UTC)
	earlier := want.Add(-24 * time.Hour)
	for _, tt := range []struct {
		name       string
		secondDate string
		want       *time.Time
	}{
		{name: "same date", secondDate: "46285.4375", want: &want},
		{name: "later date", secondDate: "46286.4375", want: &want},
		{name: "earlier date", secondDate: "46284.4375", want: &earlier},
		{name: "missing date", want: &want},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parser, db, cleanup := setupTestParser(t, nil)
			defer cleanup()
			for _, date := range []string{"46285.4375", tt.secondDate} {
				sheets := []ExcelSheet{NewExcelSheet("vInfo",
					[]string{"VM", "VM ID", "Cluster", "VI SDK UUID"},
					[]map[string]string{{"VM": "vm-1", "VM ID": "vm-001", "Cluster": "cluster1", "VI SDK UUID": "uuid-1"}})}
				if date != "" {
					sheets = append(sheets, NewExcelSheet("vMetaData", []string{"xlsx creation datetime"},
						[]map[string]string{{"xlsx creation datetime": date}}))
				}
				result, err := parser.IngestRvTools(context.Background(), createTestExcel(t, sheets...))
				require.NoError(t, err)
				require.True(t, result.IsValid())
			}
			var aboutRows, datedRows int
			require.NoError(t, db.QueryRow(`SELECT COUNT(*), COUNT("CollectionTime") FROM about`).Scan(&aboutRows, &datedRows))
			require.Equal(t, 2, aboutRows, "Each file adds its source metadata, even with the same vCenter UUID")
			if tt.secondDate == "" {
				require.Equal(t, 1, datedRows, "Missing metadata must not inherit the preceding file's date")
			} else {
				require.Equal(t, 2, datedRows)
			}
			var stagingTables int
			require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_name = 'about_raw'`).Scan(&stagingTables))
			require.Zero(t, stagingTables)
			inv, err := New(db, nil).BuildInventory(context.Background(), nil)
			require.NoError(t, err)
			require.Equal(t, tt.want, inv.CollectionTime)
		})
	}
}

// clearSharedStringIndex creates the empty shared-string cell that DuckDB
// misreads as shared string zero ("VM"), instead of only testing a literal "VM".
func clearSharedStringIndex(t *testing.T, filePath, sheetPath string) {
	t.Helper()
	f, err := zip.OpenReader(filePath)
	require.NoError(t, err)
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	changed := false
	for _, entry := range f.File {
		r, err := entry.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		if entry.Name == sheetPath {
			pattern := regexp.MustCompile(`<c r="A2"[^>]*>.*?</c>`)
			require.True(t, pattern.Match(content))
			content = pattern.ReplaceAll(content, []byte(`<c r="A2" t="s"><v></v></c>`))
			changed = true
		}
		dest, err := w.Create(entry.Name)
		require.NoError(t, err)
		_, err = dest.Write(content)
		require.NoError(t, err)
	}
	require.True(t, changed)
	require.NoError(t, w.Close())
	require.NoError(t, f.Close())
	require.NoError(t, os.WriteFile(filePath, buf.Bytes(), 0600))
}

type hostStorageTestInterceptor struct {
	store.QueryInterceptor
	queries int
	err     error
}

func (q *hostStorageTestInterceptor) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.HasPrefix(query, "WITH owners AS (") {
		q.queries++
		if q.err != nil {
			return nil, q.err
		}
	}
	return q.QueryInterceptor.QueryContext(ctx, query, args...)
}

func TestBuildInventory_HostStoragePerBuild(t *testing.T) {
	for _, tc := range []struct {
		name        string
		vmIDs       []string
		noHosts     bool
		noStorage   bool
		ambiguous   bool
		wantQueries int
	}{
		{name: "all VMs", wantQueries: 1},
		{name: "selected VMs", vmIDs: []string{"vm-1"}, wantQueries: 1},
		{name: "no storage records", noStorage: true, wantQueries: 1},
		{name: "ambiguous owners across clusters", ambiguous: true, wantQueries: 1},
		{name: "no hosts", noHosts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, db, cleanup := setupTestParser(t, nil)
			defer cleanup()
			_, err := db.Exec(`INSERT INTO about ("InstanceUuid", "APIVersion", "Product") VALUES ('vc-1', '8.0', 'vCenter');
INSERT INTO vcluster ("Name", "Object ID") VALUES ('cluster1', 'domain-c1'), ('cluster2', 'domain-c2');
INSERT INTO vinfo ("VM ID", "VM", "Cluster", "Datacenter", "VI SDK UUID", "CPUs", "Memory") VALUES
('vm-1', 'vm-1', 'cluster1', 'dc1', 'vc-1', 2, 4096), ('vm-2', 'vm-2', 'cluster2', 'dc1', 'vc-1', 2, 4096);`)
			require.NoError(t, err)
			if !tc.noHosts {
				_, err = db.Exec(`INSERT INTO vhost ("Object ID", "Host", "Cluster", "VI SDK UUID") VALUES
('host-1', 'esxi1', 'cluster1', 'vc-1'), ('host-2', 'esxi2', 'cluster2', 'vc-1');`)
				require.NoError(t, err)
			}
			if !tc.noStorage {
				_, err = db.Exec(`INSERT INTO vhba ("Host ID", "Device", "Model") VALUES
('host-1', 'vmhba1', 'initial'), ('host-2', 'vmhba1', 'initial');
INSERT INTO vhostscsi ("Host ID", "Canonical Name", "LUN Model", "HBA Device") VALUES
('host-1', 'naa.host-1', 'initial', 'vmhba1'), ('host-2', 'naa.host-2', 'initial', 'vmhba1');`)
				require.NoError(t, err)
			}
			if tc.ambiguous {
				_, err = db.Exec(`INSERT INTO vhost ("Object ID", "Host", "Cluster", "VI SDK UUID") VALUES
('host-1', 'other1', 'cluster2', 'vc-2'), ('host-2', 'other2', 'cluster1', 'vc-2');`)
				require.NoError(t, err)
			}
			recorder := &hostStorageTestInterceptor{QueryInterceptor: p.db}
			p.db = recorder
			checkStorage := func(id string, adapters []inventory.HostStorageAdapter, luns []inventory.HostStorageLun, model string) {
				t.Helper()
				if tc.noStorage || tc.ambiguous {
					require.Empty(t, adapters)
					require.Empty(t, luns)
					return
				}
				require.Equal(t, []inventory.HostStorageAdapter{{Device: "vmhba1", Model: model}}, adapters)
				require.Equal(t, []inventory.HostStorageLun{{CanonicalName: "naa." + id, Model: model, AdapterDevices: []string{"vmhba1"}}}, luns)
			}
			checkInventory := func(inv *inventory.Inventory, model string) {
				t.Helper()
				wantHosts := 2
				if tc.noHosts {
					wantHosts = 0
				} else if tc.ambiguous {
					wantHosts = 4
				}
				require.Len(t, inv.VCenter.Infra.Hosts, wantHosts)
				for _, host := range inv.VCenter.Infra.Hosts {
					checkStorage(host.ID, host.StorageAdapters, host.StorageLuns, model)
				}
				require.Len(t, inv.Clusters, 2)
				for _, id := range []string{"domain-c1", "domain-c2"} {
					require.Contains(t, inv.Clusters, id)
					require.Len(t, inv.Clusters[id].Infra.Hosts, wantHosts/2)
					for _, host := range inv.Clusters[id].Infra.Hosts {
						checkStorage(host.ID, host.StorageAdapters, host.StorageLuns, model)
					}
				}
			}

			ctx := context.Background()
			first, err := p.BuildInventory(ctx, tc.vmIDs)
			require.NoError(t, err)
			checkInventory(first, "initial")
			require.Equal(t, tc.wantQueries, recorder.queries, "aggregate globally once for the vCenter and all clusters")

			_, err = db.Exec(`UPDATE vhba SET "Model" = 'updated'; UPDATE vhostscsi SET "LUN Model" = 'updated';`)
			require.NoError(t, err)
			hosts, err := p.Hosts(ctx, Filters{}, Options{})
			require.NoError(t, err)
			require.Len(t, hosts, len(first.VCenter.Infra.Hosts))
			for _, host := range hosts {
				checkStorage(host.Id, host.StorageAdapters, host.StorageLuns, "updated")
			}
			require.Equal(t, 2*tc.wantQueries, recorder.queries, "standalone Hosts calls must read fresh storage")

			second, err := p.BuildInventory(ctx, tc.vmIDs)
			require.NoError(t, err)
			checkInventory(second, "updated")
			checkInventory(first, "initial")
			require.Equal(t, 3*tc.wantQueries, recorder.queries, "each inventory build must read fresh storage")
		})
	}
}

func TestBuildInventory_HostStorageErrorRecovery(t *testing.T) {
	p, db, cleanup := setupTestParser(t, nil)
	defer cleanup()
	_, err := db.Exec(`INSERT INTO vhost ("Object ID", "Host") VALUES ('host-1', 'esxi1');
INSERT INTO vhba ("Host ID", "Device") VALUES ('host-1', 'vmhba1');`)
	require.NoError(t, err)
	recorder := &hostStorageTestInterceptor{QueryInterceptor: p.db, err: fmt.Errorf("storage query failed")}
	p.db = recorder
	_, err = p.BuildInventory(context.Background(), nil)
	require.ErrorIs(t, err, recorder.err)
	require.Equal(t, 1, recorder.queries)

	recorder.err = nil
	inv, err := p.BuildInventory(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, inv.VCenter.Infra.Hosts, 1)
	require.Equal(t, []inventory.HostStorageAdapter{{Device: "vmhba1"}}, inv.VCenter.Infra.Hosts[0].StorageAdapters)
	require.Equal(t, 2, recorder.queries, "a failed build must not poison subsequent builds")
}
