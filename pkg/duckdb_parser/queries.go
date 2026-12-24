package duckdb_parser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/georgysavva/scany/v2/sqlscan"
	"github.com/go-viper/mapstructure/v2"

	"github.com/kubev2v/migration-planner/pkg/duckdb_parser/models"
	"github.com/kubev2v/migration-planner/pkg/inventory"
	"github.com/kubev2v/migration-planner/pkg/store"
)

// VMs returns VMs with optional filters and pagination.
func (p *Parser) VMs(ctx context.Context, filters Filters, options Options) ([]models.VM, error) {
	metadataTable, err := metadataTable(ctx, p.db)
	if err != nil {
		return nil, err
	}
	// One information_schema read resolves both the table sources and the
	// current/legacy vdisk column profile for this collection.
	tables, err := p.storageCapabilities(ctx)
	if err != nil {
		return nil, err
	}
	q, err := p.builder.vmQuery(filters, options, metadataTable, storageTopologyQuery(tables, false), tables.vdiskRDMColumns, tables.guestDisks)
	if err != nil {
		return nil, fmt.Errorf("failed to build vm query: %v", err)
	}
	return p.readVMs(ctx, q)
}

// VMCount returns the count of VMs with optional filters.
func (p *Parser) VMCount(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.VMCountQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building vm count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning vm count: %w", err)
	}
	return count, nil
}

// Datastores returns datastores with optional filters and pagination.
func (p *Parser) Datastores(ctx context.Context, filters Filters, options Options) ([]models.Datastore, error) {
	schema, err := p.inventoryStorageSchema(ctx)
	if err != nil {
		return nil, err
	}

	topology, err := StorageTopologyQuery(ctx, p.db)
	if err != nil {
		return nil, err
	}
	q, err := p.builder.datastoreQuery(filters, options, topology, schema.datastoreColumns)
	if err != nil {
		return nil, fmt.Errorf("building datastore query: %w", err)
	}
	var results []models.Datastore
	if err := sqlscan.Select(ctx, p.db, &results, q); err != nil {
		return nil, fmt.Errorf("scanning datastores: %w", err)
	}
	return results, nil
}

// Networks returns port groups in use with adapter counts and available details.
func (p *Parser) Networks(ctx context.Context, filters Filters, options Options) ([]models.Network, error) {
	q, err := p.builder.NetworkQuery(filters, options)
	if err != nil {
		return nil, fmt.Errorf("building network query: %w", err)
	}
	var results []models.Network
	if err := sqlscan.Select(ctx, p.db, &results, q); err != nil {
		return nil, fmt.Errorf("scanning networks: %w", err)
	}
	return results, nil
}

// Hosts returns hosts with optional filters and pagination.
func (p *Parser) Hosts(ctx context.Context, filters Filters, options Options) ([]models.Host, error) {
	return p.hosts(ctx, filters, options, func() (map[string]hostStorageFacts, error) {
		return p.hostStorage(ctx)
	})
}

func (p *Parser) hosts(
	ctx context.Context, filters Filters, options Options,
	loadStorage func() (map[string]hostStorageFacts, error),
) ([]models.Host, error) {
	schema, err := p.inventoryStorageSchema(ctx)
	if err != nil {
		return nil, err
	}
	q, err := p.builder.hostQuery(filters, options, schema.hostSource)
	if err != nil {
		return nil, fmt.Errorf("building host query: %w", err)
	}
	var results []models.Host
	if err := sqlscan.Select(ctx, p.db, &results, q); err != nil {
		return nil, fmt.Errorf("scanning hosts: %w", err)
	}
	if len(results) == 0 {
		return results, nil
	}
	storage, err := loadStorage()
	if err != nil {
		return nil, fmt.Errorf("reading host storage: %w", err)
	}
	for i := range results {
		facts := storage[strings.TrimSpace(results[i].Id)]
		scoped := facts.bySource[results[i].StorageSource]
		results[i].StorageAdapters = facts.adapters
		results[i].StorageLuns = mergeHostStorageLuns(facts.luns, scoped.luns)
		results[i].NvmeTopology = scoped.nvmeTopology
	}
	return results, nil
}

// Clusters returns a list of unique cluster names.
func (p *Parser) Clusters(ctx context.Context) ([]string, error) {
	q, err := p.builder.ClustersQuery()
	if err != nil {
		return nil, fmt.Errorf("building clusters query: %w", err)
	}
	var clusters []string
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying clusters: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cluster string
		if err := rows.Scan(&cluster); err != nil {
			return nil, fmt.Errorf("scanning cluster: %w", err)
		}
		clusters = append(clusters, cluster)
	}
	return clusters, rows.Err()
}

// ClusterDatacenters returns a mapping of cluster name to datacenter name.
func (p *Parser) ClusterDatacenters(ctx context.Context) (map[string]string, error) {
	q, err := p.builder.ClusterDatacentersQuery()
	if err != nil {
		return nil, fmt.Errorf("building cluster datacenters query: %w", err)
	}
	result := make(map[string]string)
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying cluster datacenters: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cluster, datacenter string
		if err := rows.Scan(&cluster, &datacenter); err != nil {
			return nil, fmt.Errorf("scanning cluster datacenter: %w", err)
		}
		result[cluster] = datacenter
	}
	return result, rows.Err()
}

// ClusterObjectIDs returns a mapping of cluster name to Object ID from vCluster sheet.
func (p *Parser) ClusterObjectIDs(ctx context.Context) (map[string]string, error) {
	q, err := p.builder.ClusterObjectIDsQuery()
	if err != nil {
		return nil, fmt.Errorf("building cluster object ids query: %w", err)
	}
	result := make(map[string]string)
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying cluster object ids: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, objectID string
		if err := rows.Scan(&name, &objectID); err != nil {
			return nil, fmt.Errorf("scanning cluster object id: %w", err)
		}
		result[name] = objectID
	}
	return result, rows.Err()
}

// OsSummary returns OS distribution with optional filters.
func (p *Parser) OsSummary(ctx context.Context, filters Filters) ([]models.Os, error) {
	q, err := p.builder.OsQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building os query: %w", err)
	}
	var results []models.Os
	if err := sqlscan.Select(ctx, p.db, &results, q); err != nil {
		return nil, fmt.Errorf("scanning OS: %w", err)
	}
	return results, nil
}

// PowerStateCounts returns VM power state distribution.
func (p *Parser) PowerStateCounts(ctx context.Context, filters Filters) (map[string]int, error) {
	q, err := p.builder.PowerStateCountsQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building power state counts query: %w", err)
	}
	return p.readStringIntMap(ctx, q)
}

// HostPowerStateCounts returns host power state distribution.
func (p *Parser) HostPowerStateCounts(ctx context.Context, filters Filters) (map[string]int, error) {
	q, err := p.builder.HostPowerStateCountsQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building host power state counts query: %w", err)
	}
	return p.readStringIntMap(ctx, q)
}

// VMCountByNetwork returns VM count per network.
func (p *Parser) VMCountByNetwork(ctx context.Context, filters Filters) (map[string]int, error) {
	q, err := p.builder.VMCountByNetworkQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building vm count by network query: %w", err)
	}
	return p.readStringIntMap(ctx, q)
}

// CPUTierDistribution returns VM distribution by CPU tier.
func (p *Parser) CPUTierDistribution(ctx context.Context, filters Filters) (map[string]int, error) {
	q, err := p.builder.CPUTierQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building cpu tier query: %w", err)
	}
	return p.readStringIntMap(ctx, q)
}

// MemoryTierDistribution returns VM distribution by memory tier.
func (p *Parser) MemoryTierDistribution(ctx context.Context, filters Filters) (map[string]int, error) {
	q, err := p.builder.MemoryTierQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building memory tier query: %w", err)
	}
	return p.readStringIntMap(ctx, q)
}

// NicTierDistribution returns VM distribution by NIC count tier.
func (p *Parser) NicTierDistribution(ctx context.Context, filters Filters) (map[string]int, error) {
	q, err := p.builder.NicTierQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building nic tier query: %w", err)
	}
	return p.readStringIntMap(ctx, q)
}

// ComplexityDistribution returns VM distribution by migration complexity category (0–4 and -1),
// including VM count and total disk size in TB per level.
func (p *Parser) ComplexityDistribution(ctx context.Context, filters Filters) (map[string]inventory.DiskSizeTierSummary, error) {
	q, err := p.builder.ComplexityDistributionQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building complexity distribution query: %w", err)
	}
	result := make(map[string]inventory.DiskSizeTierSummary)
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying complexity distribution: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var complexity string
		var summary inventory.DiskSizeTierSummary
		if err := rows.Scan(&complexity, &summary.VMCount, &summary.TotalSizeTB); err != nil {
			return nil, fmt.Errorf("scanning complexity distribution: %w", err)
		}
		result[complexity] = summary
	}
	return result, rows.Err()
}

// DiskSizeTierDistribution returns VM distribution by disk size tier.
func (p *Parser) DiskSizeTierDistribution(ctx context.Context, filters Filters) (map[string]inventory.DiskSizeTierSummary, error) {
	q, err := p.builder.DiskSizeTierQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building disk size tier query: %w", err)
	}
	result := make(map[string]inventory.DiskSizeTierSummary)
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying disk size tier: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tier string
		var summary inventory.DiskSizeTierSummary
		if err := rows.Scan(&tier, &summary.VMCount, &summary.TotalSizeTB); err != nil {
			return nil, fmt.Errorf("scanning disk size tier: %w", err)
		}
		result[tier] = summary
	}
	return result, rows.Err()
}

// DiskComplexityTierDistribution returns VM distribution by disk complexity tier.
func (p *Parser) DiskComplexityTierDistribution(ctx context.Context, filters Filters) (map[string]inventory.DiskSizeTierSummary, error) {
	q, err := p.builder.DiskComplexityTierQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building disk complexity tier query: %w", err)
	}
	result := make(map[string]inventory.DiskSizeTierSummary)
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying disk complexity tier: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tier string
		var summary inventory.DiskSizeTierSummary
		if err := rows.Scan(&tier, &summary.VMCount, &summary.TotalSizeTB); err != nil {
			return nil, fmt.Errorf("scanning disk complexity tier: %w", err)
		}
		result[tier] = summary
	}
	return result, rows.Err()
}

// DiskTypeSummary returns disk usage aggregated by datastore type.
func (p *Parser) DiskTypeSummary(ctx context.Context, filters Filters) ([]inventory.DiskTypeSummary, error) {
	q, err := p.builder.DiskTypeSummaryQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("building disk type summary query: %w", err)
	}
	var results []inventory.DiskTypeSummary
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying disk type summary: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var s inventory.DiskTypeSummary
		if err := rows.Scan(&s.Type, &s.VMCount, &s.TotalSizeTB); err != nil {
			return nil, fmt.Errorf("scanning disk type summary: %w", err)
		}
		results = append(results, s)
	}
	return results, rows.Err()
}

// TotalResources returns aggregated resource totals.
func (p *Parser) TotalResources(ctx context.Context, filters Filters) (ResourceTotals, error) {
	q, err := p.builder.ResourceTotalsQuery(filters)
	if err != nil {
		return ResourceTotals{}, fmt.Errorf("building resource totals query: %w", err)
	}
	var r ResourceTotals
	if err := p.db.QueryRowContext(ctx, q).Scan(
		&r.TotalCPUCores, &r.TotalRAMGB, &r.TotalDiskCount, &r.TotalDiskGB, &r.TotalNICCount,
	); err != nil {
		return ResourceTotals{}, fmt.Errorf("scanning resource totals: %w", err)
	}
	return r, nil
}

// AllocatedVCPUs returns sum of vCPUs for powered-on VMs.
func (p *Parser) AllocatedVCPUs(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.AllocatedVCPUsQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building allocated vcpus query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning allocated vcpus: %w", err)
	}
	return count, nil
}

// AllocatedMemoryMB returns sum of memory (MB) for powered-on VMs.
func (p *Parser) AllocatedMemoryMB(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.AllocatedMemoryQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building allocated memory query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning allocated memory: %w", err)
	}
	return count, nil
}

// TotalHostCPUCores returns sum of physical CPU cores across hosts.
func (p *Parser) TotalHostCPUCores(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.TotalHostCPUsQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building total host cpus query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning total host cpus: %w", err)
	}
	return count, nil
}

// TotalHostMemoryMB returns sum of host memory (MB).
func (p *Parser) TotalHostMemoryMB(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.TotalHostMemoryQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building total host memory query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning total host memory: %w", err)
	}
	return count, nil
}

// MigratableVMCount returns count of VMs without Critical concerns.
func (p *Parser) MigratableVMCount(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.MigratableCountQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building migratable count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning migratable count: %w", err)
	}
	return count, nil
}

// MigratableWithWarningsVMCount returns count of VMs with Warning but no Critical concerns.
func (p *Parser) MigratableWithWarningsVMCount(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.MigratableWithWarningsCountQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building migratable with warnings count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning migratable with warnings count: %w", err)
	}
	return count, nil
}

// NotMigratableVMCount returns count of VMs with Critical concerns.
func (p *Parser) NotMigratableVMCount(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.NotMigratableCountQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building not migratable count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning not migratable count: %w", err)
	}
	return count, nil
}

// MigrationIssues returns aggregated migration issues by category.
func (p *Parser) MigrationIssues(ctx context.Context, filters Filters, category string) ([]inventory.MigrationIssue, error) {
	q, err := p.builder.MigrationIssuesQuery(filters, category)
	if err != nil {
		return nil, fmt.Errorf("building migration issues query: %w", err)
	}
	var results []inventory.MigrationIssue
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying migration issues: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var m inventory.MigrationIssue
		if err := rows.Scan(&m.ID, &m.Label, &m.Category, &m.Assessment, &m.Count); err != nil {
			return nil, fmt.Errorf("scanning migration issue: %w", err)
		}
		results = append(results, m)
	}
	return results, rows.Err()
}

// IssuesBreakdown returns the count of distinct VMs per concern category.
func (p *Parser) IssuesBreakdown(ctx context.Context, filters Filters) (inventory.IssuesBreakdown, error) {
	q, err := p.builder.IssuesBreakdownQuery(filters)
	if err != nil {
		return inventory.IssuesBreakdown{}, fmt.Errorf("building issues breakdown query: %w", err)
	}
	var result inventory.IssuesBreakdown
	if err := p.db.QueryRowContext(ctx, q).Scan(
		&result.Critical, &result.Warning, &result.Information, &result.Advisory, &result.Error,
	); err != nil {
		return inventory.IssuesBreakdown{}, fmt.Errorf("scanning issues breakdown: %w", err)
	}
	return result, nil
}

// ResourceBreakdowns returns all resource breakdowns by migrability status.
func (p *Parser) ResourceBreakdowns(ctx context.Context, filters Filters) (AllResourceBreakdowns, error) {
	q, err := p.builder.ResourceBreakdownsQuery(filters)
	if err != nil {
		return AllResourceBreakdowns{}, fmt.Errorf("building resource breakdowns query: %w", err)
	}
	var result AllResourceBreakdowns
	if err := p.db.QueryRowContext(ctx, q).Scan(
		&result.CpuCores.Total, &result.CpuCores.TotalForMigratable,
		&result.CpuCores.TotalForMigratableWithWarnings, &result.CpuCores.TotalForNotMigratable,
		&result.RamGB.Total, &result.RamGB.TotalForMigratable,
		&result.RamGB.TotalForMigratableWithWarnings, &result.RamGB.TotalForNotMigratable,
		&result.DiskCount.Total, &result.DiskCount.TotalForMigratable,
		&result.DiskCount.TotalForMigratableWithWarnings, &result.DiskCount.TotalForNotMigratable,
		&result.DiskGB.Total, &result.DiskGB.TotalForMigratable,
		&result.DiskGB.TotalForMigratableWithWarnings, &result.DiskGB.TotalForNotMigratable,
		&result.NicCount.Total, &result.NicCount.TotalForMigratable,
		&result.NicCount.TotalForMigratableWithWarnings, &result.NicCount.TotalForNotMigratable,
	); err != nil {
		return AllResourceBreakdowns{}, fmt.Errorf("scanning resource breakdowns: %w", err)
	}
	return result, nil
}

// VCenterID returns the vCenter instance UUID from the `about` table.
func (p *Parser) VCenterID(ctx context.Context) (string, error) {
	a, err := p.about(ctx)
	if err != nil {
		return "", err
	}

	return a.InstanceUuid, nil
}

// VCenterApiVersion returns the matching vCenter APIVersion from the `about` table.
func (p *Parser) VCenterApiVersion(ctx context.Context) (string, error) {
	a, err := p.about(ctx)
	if err != nil {
		return "", err
	}
	return a.APIVersion, nil
}

// DatacenterCount returns count of unique datacenters.
func (p *Parser) DatacenterCount(ctx context.Context) (int, error) {
	q, err := p.builder.DatacenterCountQuery()
	if err != nil {
		return 0, fmt.Errorf("building datacenter count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning datacenter count: %w", err)
	}
	return count, nil
}

// VMsWithSharedDisksCount returns count of VMs that have at least one shared disk.
func (p *Parser) VMsWithSharedDisksCount(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.VMsWithSharedDisksCountQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building vms with shared disks count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning vms with shared disks count: %w", err)
	}
	return count, nil
}

// VMsWithRDMCount returns count of VMs that have at least one RDM disk.
func (p *Parser) VMsWithRDMCount(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.VMsWithRDMCountQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building vms with rdm count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning vms with rdm count: %w", err)
	}
	return count, nil
}

// VMsWithFaultToleranceCount returns count of VMs that have Fault Tolerance enabled.
func (p *Parser) VMsWithFaultToleranceCount(ctx context.Context, filters Filters) (int, error) {
	q, err := p.builder.VMsWithFaultToleranceCountQuery(filters)
	if err != nil {
		return 0, fmt.Errorf("building vms with fault tolerance count query: %w", err)
	}
	var count int
	if err := p.db.QueryRowContext(ctx, q).Scan(&count); err != nil {
		return 0, fmt.Errorf("scanning vms with fault tolerance count: %w", err)
	}
	return count, nil
}

// ClustersPerDatacenter returns cluster count per datacenter.
func (p *Parser) ClustersPerDatacenter(ctx context.Context) ([]int, error) {
	q, err := p.builder.ClustersPerDatacenterQuery()
	if err != nil {
		return nil, fmt.Errorf("building clusters per datacenter query: %w", err)
	}
	var counts []int
	rows, err := p.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("querying clusters per datacenter: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var dc string
		var count int
		if err := rows.Scan(&dc, &count); err != nil {
			return nil, fmt.Errorf("scanning clusters per datacenter: %w", err)
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

// ClusterFeatures returns cluster features including DRS settings.
func (p *Parser) ClusterFeatures(ctx context.Context, clusterName string) (*models.ClusterFeatures, error) {
	q, err := p.builder.ClusterFeaturesQuery(clusterName)
	if err != nil {
		return nil, fmt.Errorf("building cluster features query: %w", err)
	}

	var cluster models.ClusterFeatures
	err = p.db.QueryRowContext(ctx, q).Scan(
		&cluster.DrsEnabled,
		&cluster.DrsMode,
		&cluster.HaEnabled,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("cluster features not found for cluster %q: %w", clusterName, err)
		}
		return nil, fmt.Errorf("scanning cluster features: %w", err)
	}

	return &cluster, nil
}

// readStringIntMap is a helper for reading (string, int) result sets into a map.
func (p *Parser) readStringIntMap(ctx context.Context, query string) (map[string]int, error) {
	result := make(map[string]int)
	rows, err := p.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("querying: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key string
		var count int
		if err := rows.Scan(&key, &count); err != nil {
			return nil, fmt.Errorf("scanning: %w", err)
		}
		result[key] = count
	}
	return result, rows.Err()
}

// readVMs reads VMs from a query result with manual scanning for complex nested types.
func (p *Parser) readVMs(ctx context.Context, query string) ([]models.VM, error) {
	rows, err := p.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("querying VMs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var vms []models.VM
	for rows.Next() {
		var vm models.VM
		var metadata any
		if err := rows.Scan(
			&vm.ID,
			&vm.Name,
			&vm.Folder,
			&vm.Host,
			&vm.UUID,
			&vm.Firmware,
			&vm.PowerState,
			&vm.ConnectionState,
			&vm.FaultToleranceEnabled,
			&vm.CpuCount,
			&vm.MemoryMB,
			&vm.GuestName,
			&vm.GuestNameFromVmwareTools,
			&vm.HostName,
			&vm.IpAddress,
			&vm.StorageUsed,
			&vm.IsTemplate,
			&vm.ChangeTrackingEnabled,
			&vm.DiskEnableUuid,
			&vm.Datacenter,
			&vm.Cluster,
			&vm.HWVersion,
			&vm.TotalDiskCapacityMiB,
			&vm.ProvisionedMiB,
			&vm.ResourcePool,
			&vm.OsDiskComplexity,
			&vm.CpuHotAddEnabled,
			&vm.CpuHotRemoveEnabled,
			&vm.CpuSockets,
			&vm.CoresPerSocket,
			&vm.MemoryHotAddEnabled,
			&vm.BalloonedMemory,
			&vm.GuestDisks,
			&vm.Disks,
			&vm.NICs,
			&vm.Networks,
			&vm.Concerns,
			&vm.MigrationExcluded,
			&vm.Labels,
			&vm.GuestApps,
			&metadata,
		); err != nil {
			return nil, fmt.Errorf("scanning VM row: %w", err)
		}

		if err := mapstructure.Decode(metadata, &vm.Metadata); err != nil {
			return nil, fmt.Errorf("scanning VM metadata: %w", err)
		}

		// Propagate VM's CBT setting to each disk for OPA per-disk CBT validation
		for i := range vm.Disks {
			vm.Disks[i].ChangeTrackingEnabled = vm.ChangeTrackingEnabled
		}

		vms = append(vms, vm)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating VM rows: %w", err)
	}
	return vms, nil
}

// about returns the single row from the `about` table (vCenter API version, product, instance UUID).
func (p *Parser) about(ctx context.Context) (models.About, error) {
	q, err := p.builder.AboutQuery()
	if err != nil {
		return models.About{}, fmt.Errorf("building about query: %w", err)
	}
	var (
		apiVersion   sql.NullString
		product      sql.NullString
		instanceUUID sql.NullString
	)
	if err := p.db.QueryRowContext(ctx, q).Scan(&apiVersion, &product, &instanceUUID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return models.About{}, nil
		}
		return models.About{}, fmt.Errorf("scanning about: %w", err)
	}
	return models.About{
		APIVersion:   apiVersion.String,
		Product:      product.String,
		InstanceUuid: instanceUUID.String,
	}, nil
}

// metadataTable returns the metadata relation, including an empty fallback for older collections.
func metadataTable(ctx context.Context, db store.QueryInterceptor) (string, error) {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.tables
		WHERE table_catalog = current_database() AND table_schema = 'main' AND table_name = 'vm_metadata'
	)`).Scan(&exists); err != nil {
		return "", fmt.Errorf("checking metadata table: %w", err)
	}
	if !exists {
		return "(SELECT NULL::VARCHAR AS vm_id, NULL::VARCHAR AS key, NULL::VARCHAR AS value WHERE false)", nil
	}
	return "vm_metadata", nil
}

// CollectionTime reads the oldest known source date from the collected data.
func (p *Parser) CollectionTime(ctx context.Context) (*time.Time, error) {
	query, err := p.builder.CollectionTimeQuery()
	if err != nil {
		return nil, fmt.Errorf("building collection time query: %w", err)
	}
	var collectedAt sql.NullTime
	if err := p.db.QueryRowContext(ctx, query).Scan(&collectedAt); err != nil {
		return nil, fmt.Errorf("reading collection time: %w", err)
	}
	if !collectedAt.Valid {
		return nil, nil
	}
	utc := collectedAt.Time.UTC()
	return &utc, nil
}
