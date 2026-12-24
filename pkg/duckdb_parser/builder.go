package duckdb_parser

import (
	"bytes"
	"embed"
	"fmt"
	"sort"
	"strings"
	"text/template"

	"github.com/kubev2v/migration-planner-common/estimations/complexity"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

var osScoreToLevel = map[complexity.Score]string{
	complexity.ScoreUnsupported: "unsupported",
	complexity.ScoreLevel1:      "easy",
	complexity.ScoreLevel2:      "medium",
	complexity.ScoreLevel3:      "hard",
	complexity.ScoreLevel4:      "database",
	complexity.ScoreOutOfScope:  "out_of_scope",
}

var diskScoreToLevel = map[complexity.Score]string{
	complexity.ScoreLevel1: "easy",
	complexity.ScoreLevel2: "medium",
	complexity.ScoreLevel3: "hard",
	complexity.ScoreLevel4: "whiteglove",
}

// getTemplate reads a template from the embedded filesystem.
func getTemplate(name string) (string, error) {
	content, err := templateFS.ReadFile("templates/" + name + ".go.tmpl")
	if err != nil {
		return "", fmt.Errorf("reading template %s: %w", name, err)
	}
	return string(content), nil
}

// mustGetTemplate reads a template and panics on error (for init-time loading).
func mustGetTemplate(name string) string {
	content, err := getTemplate(name)
	if err != nil {
		panic(err)
	}
	return content
}

// QueryBuilder builds SQL queries from templates.
type QueryBuilder struct{}

// NewBuilder creates a new Builder.
func NewBuilder() *QueryBuilder {
	return &QueryBuilder{}
}

type ingestParams struct {
	FilePath       string
	HasMetadata    bool
	MultipathSlots [8]int
}

// CreateSchemaQuery returns queries to create all RVTools tables with proper schema.
func (b *QueryBuilder) CreateSchemaQuery() (string, error) {
	return b.buildQuery("create_schema", mustGetTemplate("create_schema"), nil)
}

// CleanupQuery returns queries to delete all data from RVTools tables, allowing schema reuse.
func (b *QueryBuilder) CleanupQuery() (string, error) {
	return b.buildQuery("cleanup", mustGetTemplate("cleanup"), nil)
}

// IngestRvtoolsQuery returns a query that inserts data from an RVTools Excel file into schema tables.
func (b *QueryBuilder) IngestRvtoolsQuery(filePath string, hasMetadata bool) (string, error) {
	params := ingestParams{
		FilePath:       filePath,
		HasMetadata:    hasMetadata,
		MultipathSlots: [8]int{1, 2, 3, 4, 5, 6, 7, 8},
	}
	return b.buildQuery("ingest_rvtools", mustGetTemplate("ingest_rvtools"), params)
}

// CollectionTimeQuery returns the oldest known source date.
func (b *QueryBuilder) CollectionTimeQuery() (string, error) {
	return b.buildQuery("collection_time_query", mustGetTemplate("collection_time_query"), nil)
}

// IngestSqliteQuery returns a query that creates RVTools-shaped tables from a forklift SQLite database.
func (b *QueryBuilder) IngestSqliteQuery(filePath string) (string, error) {
	return b.buildQuery("ingest_sqlite", mustGetTemplate("ingest_sqlite"), ingestParams{FilePath: filePath})
}

// queryParams holds all template parameters for queries.
type queryParams struct {
	HostStorageSource       bool
	StorageArrays           bool
	StorageContainerID      bool
	GuestDisks              bool
	MetadataTable           string
	StorageTopology         string
	RDMColumns              bool
	NetworkTopology         string
	NetworkColumns          string
	ClusterFilter           string
	OSFilter                string
	PowerStateFilter        string
	VmIDFilter              string
	VMListFilter            string
	FaultTolerancePredicate string
	Category                string
	OSCaseClauses           string
	ComplexityMatrixClauses string
	Limit                   int
	Offset                  int
}

const faultToleranceEnabledStates = "'enabled', 'running', 'starting', 'needSecondary', 'primary', 'secondary'"

// faultToleranceEnabledPredicate keeps per-VM and aggregate FT classifications aligned.
func faultToleranceEnabledPredicate(tableAlias string) string {
	return fmt.Sprintf(`COALESCE(%s."FT State" IN (%s), false)`, tableAlias, faultToleranceEnabledStates)
}

// staticStorageTables is the fallback source set for callers that build
// queries without an open collection, matching the parser-created table names.
var staticStorageTables = storageTableSources{hba: "vhba", scsi: "vhostscsi"}

// VMQuery builds the VM query with filters and pagination.
func (b *QueryBuilder) VMQuery(filters Filters, options Options) (string, error) {
	return b.vmQuery(filters, options, "vm_metadata", storageTopologyQuery(staticStorageTables, false), false, true)
}

func (b *QueryBuilder) vmQuery(filters Filters, options Options, metadataTable, storageTopology string, rdmColumns, guestDisks bool) (string, error) {
	const maxNetworkNumbers = 8 // RVTools vInfo has Network #1 through Network #8
	quoted := make([]string, 0, maxNetworkNumbers)
	for i := 1; i <= maxNetworkNumbers; i++ {
		quoted = append(quoted, fmt.Sprintf(`i."Network #%d"`, i))
	}
	networkColumns := strings.Join(quoted, ", ")

	params := queryParams{
		GuestDisks:              guestDisks,
		MetadataTable:           metadataTable,
		StorageTopology:         storageTopology,
		RDMColumns:              rdmColumns,
		NetworkTopology:         networkTopologyQuery(),
		NetworkColumns:          networkColumns,
		ClusterFilter:           escapeSQLString(filters.Cluster),
		OSFilter:                escapeSQLString(filters.OS),
		PowerStateFilter:        escapeSQLString(filters.PowerState),
		VmIDFilter:              escapeSQLString(filters.VmId),
		VMListFilter:            buildVMListFilter(filters.VMList, "i"),
		FaultTolerancePredicate: faultToleranceEnabledPredicate("i"),
		Limit:                   options.Limit,
		Offset:                  options.Offset,
	}
	return b.buildQuery("vm_query", mustGetTemplate("storage_backing")+mustGetTemplate("vm_query"), params)
}

// DatastoreQuery builds the datastore query with filters and pagination.
func (b *QueryBuilder) DatastoreQuery(filters Filters, options Options) (string, error) {
	return b.datastoreQuery(filters, options, storageTopologyQuery(staticStorageTables, false), datastoreColumns{arrays: true, container: true})
}

func (b *QueryBuilder) datastoreQuery(filters Filters, options Options, storageTopology string, columns datastoreColumns) (string, error) {
	params := queryParams{
		StorageArrays:      columns.arrays,
		StorageContainerID: columns.container,
		StorageTopology:    storageTopology,
		ClusterFilter:      escapeSQLString(filters.Cluster),
		Limit:              options.Limit,
		Offset:             options.Offset,
	}
	return b.buildQuery("datastore_query", mustGetTemplate("storage_backing")+mustGetTemplate("datastore_query"), params)
}

// NetworkQuery builds the network query with filters and pagination.
func (b *QueryBuilder) NetworkQuery(filters Filters, options Options) (string, error) {
	params := queryParams{
		NetworkTopology: networkTopologyQuery(),
		ClusterFilter:   escapeSQLString(filters.Cluster),
		VMListFilter:    buildVMListFilter(filters.VMList, "i"),
		Limit:           options.Limit,
		Offset:          options.Offset,
	}
	return b.buildQuery("network_query", mustGetTemplate("network_query"), params)
}

// NetworkTopologyQuery returns shared interface, port-group and switch relationships.
func (b *QueryBuilder) NetworkTopologyQuery() (string, error) {
	return b.buildQuery("network_topology", networkTopologyQuery(), nil)
}

// HostQuery builds a host query with filters and pagination.
func (b *QueryBuilder) HostQuery(filters Filters, options Options) (string, error) {
	return b.hostQuery(filters, options, false)
}

func (b *QueryBuilder) hostQuery(filters Filters, options Options, storageSource bool) (string, error) {
	params := queryParams{
		HostStorageSource: storageSource,
		ClusterFilter:     escapeSQLString(filters.Cluster),
		Limit:             options.Limit,
		Offset:            options.Offset,
	}
	return b.buildQuery("host_query", mustGetTemplate("host_query"), params)
}

// OsQuery builds the OS summary query with filters.
func (b *QueryBuilder) OsQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "v"),
	}
	return b.buildQuery("os_query", mustGetTemplate("os_query"), params)
}

// ClustersQuery builds the clusters query.
func (b *QueryBuilder) ClustersQuery() (string, error) {
	return b.buildQuery("clusters_query", mustGetTemplate("clusters_query"), nil)
}

// ClusterDatacentersQuery builds the cluster to datacenter mapping query.
func (b *QueryBuilder) ClusterDatacentersQuery() (string, error) {
	return b.buildQuery("cluster_datacenters_query", mustGetTemplate("cluster_datacenters_query"), nil)
}

// ClusterObjectIDsQuery builds the cluster name to Object ID mapping query.
func (b *QueryBuilder) ClusterObjectIDsQuery() (string, error) {
	return b.buildQuery("cluster_object_ids_query", mustGetTemplate("cluster_object_ids_query"), nil)
}

// ClusterFeaturesQuery builds query to get cluster features.
func (b *QueryBuilder) ClusterFeaturesQuery(clusterName string) (string, error) {
	params := struct{ ClusterName string }{ClusterName: escapeSQLString(clusterName)}
	return b.buildQuery("cluster_features_query", mustGetTemplate("cluster_features_query"), params)
}

// VMCountQuery builds the VM count query with filters.
func (b *QueryBuilder) VMCountQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter:    escapeSQLString(filters.Cluster),
		PowerStateFilter: escapeSQLString(filters.PowerState),
		VMListFilter:     buildVMListFilter(filters.VMList, ""),
	}
	return b.buildQuery("vm_count_query", mustGetTemplate("vm_count_query"), params)
}

// PowerStateCountsQuery builds the power state counts query.
func (b *QueryBuilder) PowerStateCountsQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, ""),
	}
	return b.buildQuery("power_state_counts_query", mustGetTemplate("power_state_counts_query"), params)
}

// HostPowerStateCountsQuery builds the host power state counts query.
func (b *QueryBuilder) HostPowerStateCountsQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
	}
	return b.buildQuery("host_power_state_counts_query", mustGetTemplate("host_power_state_counts_query"), params)
}

// CPUTierQuery builds the CPU tier distribution query.
func (b *QueryBuilder) CPUTierQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, ""),
	}
	return b.buildQuery("cpu_tier_query", mustGetTemplate("cpu_tier_query"), params)
}

// MemoryTierQuery builds the memory tier distribution query.
func (b *QueryBuilder) MemoryTierQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, ""),
	}
	return b.buildQuery("memory_tier_query", mustGetTemplate("memory_tier_query"), params)
}

// NicTierQuery builds the NIC count tier distribution query.
func (b *QueryBuilder) NicTierQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("nic_tier_query", mustGetTemplate("nic_tier_query"), params)
}

// ComplexityDistributionQuery builds the complexity distribution query.
func (b *QueryBuilder) ComplexityDistributionQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("complexity_distribution_query", mustGetTemplate("complexity_distribution_query"), params)
}

// DiskSizeTierQuery builds the disk size tier distribution query.
func (b *QueryBuilder) DiskSizeTierQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("disk_size_tier_query", mustGetTemplate("disk_size_tier_query"), params)
}

// DiskComplexityTierQuery builds the disk complexity tier distribution query.
func (b *QueryBuilder) DiskComplexityTierQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("disk_complexity_tier_query", mustGetTemplate("disk_complexity_tier_query"), params)
}

// DiskTypeSummaryQuery builds the disk type summary query.
func (b *QueryBuilder) DiskTypeSummaryQuery(filters Filters) (string, error) {
	params := queryParams{
		StorageTopology: DatastoreResolutionQuery(),
		ClusterFilter:   escapeSQLString(filters.Cluster),
		VMListFilter:    buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("disk_type_summary_query", mustGetTemplate("disk_type_summary_query"), params)
}

// ResourceTotalsQuery builds the resource totals query.
func (b *QueryBuilder) ResourceTotalsQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("resource_totals_query", mustGetTemplate("resource_totals_query"), params)
}

// AllocatedVCPUsQuery builds the allocated vCPUs query.
func (b *QueryBuilder) AllocatedVCPUsQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, ""),
	}
	return b.buildQuery("allocated_vcpus_query", mustGetTemplate("allocated_vcpus_query"), params)
}

// AllocatedMemoryQuery builds the allocated memory query.
func (b *QueryBuilder) AllocatedMemoryQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, ""),
	}
	return b.buildQuery("allocated_memory_query", mustGetTemplate("allocated_memory_query"), params)
}

// TotalHostCPUsQuery builds the total host CPUs query.
func (b *QueryBuilder) TotalHostCPUsQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
	}
	return b.buildQuery("total_host_cpus_query", mustGetTemplate("total_host_cpus_query"), params)
}

// TotalHostMemoryQuery builds the total host memory query.
func (b *QueryBuilder) TotalHostMemoryQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
	}
	return b.buildQuery("total_host_memory_query", mustGetTemplate("total_host_memory_query"), params)
}

// VMCountByNetworkQuery builds the VM count by network query.
func (b *QueryBuilder) VMCountByNetworkQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("vm_count_by_network_query", mustGetTemplate("vm_count_by_network_query"), params)
}

// DatacenterCountQuery builds the datacenter count query.
func (b *QueryBuilder) DatacenterCountQuery() (string, error) {
	return b.buildQuery("datacenter_count_query", mustGetTemplate("datacenter_count_query"), nil)
}

// ClustersPerDatacenterQuery builds the clusters per datacenter query.
func (b *QueryBuilder) ClustersPerDatacenterQuery() (string, error) {
	return b.buildQuery("clusters_per_datacenter_query", mustGetTemplate("clusters_per_datacenter_query"), nil)
}

// MigratableCountQuery builds the migratable VMs count query.
func (b *QueryBuilder) MigratableCountQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("migratable_count_query", mustGetTemplate("migratable_count_query"), params)
}

// MigratableWithWarningsCountQuery builds the migratable with warnings count query.
func (b *QueryBuilder) MigratableWithWarningsCountQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("migratable_with_warnings_count_query", mustGetTemplate("migratable_with_warnings_count_query"), params)
}

// NotMigratableCountQuery builds the not migratable VMs count query.
func (b *QueryBuilder) NotMigratableCountQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("not_migratable_count_query", mustGetTemplate("not_migratable_count_query"), params)
}

// MigrationIssuesQuery builds the migration issues query.
func (b *QueryBuilder) MigrationIssuesQuery(filters Filters, category string) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		Category:      escapeSQLString(category),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("migration_issues_query", mustGetTemplate("migration_issues_query"), params)
}

// IssuesBreakdownQuery builds the issues breakdown query.
func (b *QueryBuilder) IssuesBreakdownQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("issues_breakdown_query", mustGetTemplate("issues_breakdown_query"), params)
}

// ResourceBreakdownsQuery builds the resource breakdowns query.
func (b *QueryBuilder) ResourceBreakdownsQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("resource_breakdowns_query", mustGetTemplate("resource_breakdowns_query"), params)
}

// AboutQuery builds the query for the single `about` table row (API/product/uuid).
func (b *QueryBuilder) AboutQuery() (string, error) {
	return b.buildQuery("about_query", mustGetTemplate("about_query"), nil)
}

// VMsWithSharedDisksCountQuery builds the VMs with shared disks count query.
func (b *QueryBuilder) VMsWithSharedDisksCountQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("vms_with_shared_disks_count_query", mustGetTemplate("vms_with_shared_disks_count_query"), params)
}

// VMsWithRDMCountQuery builds the VMs with RDM count query.
func (b *QueryBuilder) VMsWithRDMCountQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter: escapeSQLString(filters.Cluster),
		VMListFilter:  buildVMListFilter(filters.VMList, "i"),
	}
	return b.buildQuery("vms_with_rdm_count_query", mustGetTemplate("vms_with_rdm_count_query"), params)
}

// VMsWithFaultToleranceCountQuery builds the VMs with Fault Tolerance enabled count query.
func (b *QueryBuilder) VMsWithFaultToleranceCountQuery(filters Filters) (string, error) {
	params := queryParams{
		ClusterFilter:           escapeSQLString(filters.Cluster),
		VMListFilter:            buildVMListFilter(filters.VMList, "i"),
		FaultTolerancePredicate: faultToleranceEnabledPredicate("i"),
	}
	return b.buildQuery("vms_with_fault_tolerance_count_query", mustGetTemplate("vms_with_fault_tolerance_count_query"), params)
}

// generateOSCaseClauses reads complexity.OSDifficultyScores and generates SQL WHEN clauses.
func generateOSCaseClauses() string {
	var clauses []string
	for keyword, score := range complexity.OSDifficultyScores {
		level := osScoreToLevel[score]
		clauses = append(clauses, fmt.Sprintf(
			"            WHEN LOWER(effective_os) LIKE '%%%s%%' THEN '%s'", strings.ToLower(keyword), level))
	}
	sort.Strings(clauses) // deterministic output
	return strings.Join(clauses, "\n")
}

// generateComplexityMatrixCaseClauses reads complexity.ComplexityMatrix and generates
// SQL WHEN clauses for the combined OS+disk complexity CASE expression.
func generateComplexityMatrixCaseClauses() string {
	// Collect and sort outer (OS) keys for deterministic output.
	osKeys := make([]complexity.Score, 0, len(complexity.ComplexityMatrix))
	for osScore := range complexity.ComplexityMatrix {
		osKeys = append(osKeys, osScore)
	}
	sort.Ints(osKeys)

	var clauses []string
	for _, osScore := range osKeys {
		inner := complexity.ComplexityMatrix[osScore]
		osLevel := osScoreToLevel[osScore]

		// Collect and sort inner (disk) keys for deterministic output.
		diskKeys := make([]complexity.Score, 0, len(inner))
		for diskScore := range inner {
			diskKeys = append(diskKeys, diskScore)
		}
		sort.Ints(diskKeys)

		for _, diskScore := range diskKeys {
			combined := inner[diskScore]
			diskLevel := diskScoreToLevel[diskScore]
			clauses = append(clauses, fmt.Sprintf(
				"            WHEN o.os_level = '%s' AND dl.disk_level = '%s' THEN %d",
				osLevel, diskLevel, combined))
		}
	}
	return strings.Join(clauses, "\n")
}

// PopulateComplexityQuery returns a query that computes and stores per-VM migration complexity.
func (b *QueryBuilder) PopulateComplexityQuery() (string, error) {
	params := queryParams{
		OSCaseClauses:           generateOSCaseClauses(),
		ComplexityMatrixClauses: generateComplexityMatrixCaseClauses(),
	}
	return b.buildQuery("populate_complexity", mustGetTemplate("populate_complexity"), params)
}

// buildVMListFilter creates a SQL IN clause for filtering by VM IDs.
// Returns an empty string if the VMList is empty.
// tableAlias is the optional table alias (e.g., "i") - use empty string for no alias.
func buildVMListFilter(vmList []string, tableAlias string) string {
	if len(vmList) == 0 {
		return ""
	}

	// Escape and quote each VM ID
	quoted := make([]string, len(vmList))
	for i, vmID := range vmList {
		// Escape single quotes by doubling them
		escaped := strings.ReplaceAll(vmID, "'", "''")
		quoted[i] = fmt.Sprintf("'%s'", escaped)
	}

	// Build column reference with or without alias
	columnRef := "\"VM ID\""
	if tableAlias != "" {
		columnRef = fmt.Sprintf("%s.\"VM ID\"", tableAlias)
	}

	return fmt.Sprintf(" AND %s IN (%s)", columnRef, strings.Join(quoted, ", "))
}

func networkTopologyQuery() string {
	return mustGetTemplate("network_topology")
}

func (b *QueryBuilder) buildQuery(name, tmplContent string, params any) (string, error) {
	tmpl, err := template.New(name).Parse(tmplContent)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, params); err != nil {
		return "", err
	}
	return strings.TrimSpace(buf.String()), nil
}
