package duckdb_parser

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/kubev2v/migration-planner/internal/util"
	"github.com/kubev2v/migration-planner/pkg/duckdb_parser/models"
	"github.com/kubev2v/migration-planner/pkg/inventory"
)

// BuildInventory constructs domain inventory from parsed data.
// It builds both vcenter-level and per-cluster inventories.
// vmList is an optional list of VM IDs to include in the inventory.
// If vmList is provided, only VMs in the list will be included in the inventory.
// If vmList is nil or empty, all VMs will be included (existing behavior).
func (p *Parser) BuildInventory(ctx context.Context, vmList []string) (*inventory.Inventory, error) {
	// Get vCenter ID
	canPersistClusterIDs := true
	vcenterID, err := p.VCenterID(ctx)
	if err != nil {
		zap.S().Named("duckdb_parser").Warnf("Failed to get vCenter ID: %v", err)
		vcenterID = ""
		canPersistClusterIDs = false
	}

	// Resolve ownership globally once per build. Load lazily so inventories
	// without hosts skip storage queries, and later builds read fresh data.
	loadStorage := sync.OnceValues(func() (map[string]hostStorageFacts, error) {
		return p.hostStorage(ctx)
	})

	// Build vcenter-level inventory (no cluster filter, optional VM list filter)
	vcenterData, err := p.buildInventoryData(ctx, Filters{VMList: vmList}, loadStorage)
	if err != nil {
		return nil, fmt.Errorf("building vcenter inventory: %w", err)
	}

	// Get vCenter API version
	vcenterVersion, err := p.VCenterApiVersion(ctx)
	if err != nil {
		zap.S().Named("duckdb_parser").Warnf("Failed to get vCenter API version: %v", err)
		vcenterVersion = ""
	}

	// Get list of clusters
	clusters, err := p.Clusters(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting clusters: %w", err)
	}

	// Get cluster name to Object ID mapping from vCluster sheet
	clusterObjectIDs, err := p.ClusterObjectIDs(ctx)
	if err != nil {
		zap.S().Named("duckdb_parser").Warnf("Failed to get cluster object IDs: %v", err)
		clusterObjectIDs = make(map[string]string)
		canPersistClusterIDs = false
	}
	zap.S().Named("duckdb_parser").Infof("Found %d clusters in vCluster sheet", len(clusterObjectIDs))

	// Get cluster to datacenter mapping for fallback ID generation
	clusterDatacenters, err := p.ClusterDatacenters(ctx)
	if err != nil {
		zap.S().Named("duckdb_parser").Warnf("Failed to get cluster datacenters: %v", err)
		clusterDatacenters = make(map[string]string)
		canPersistClusterIDs = false
	}

	// Build per-cluster inventories with cluster IDs from vCluster or generated
	clusterInventories := make(map[string]inventory.InventoryData)
	for _, clusterName := range clusters {
		clusterFilters := Filters{Cluster: clusterName, VMList: vmList}
		clusterInv, err := p.buildInventoryData(ctx, clusterFilters, loadStorage)
		if err != nil {
			zap.S().Named("duckdb_parser").Warnf("Failed to build inventory for cluster %s: %v", clusterName, err)
			continue
		}

		// Use Object ID from vCluster sheet if available, otherwise generate
		clusterID := resolveClusterID(clusterName, clusterObjectIDs, clusterDatacenters, vcenterID)
		if _, exists := clusterObjectIDs[clusterName]; !exists {
			// Avoid creating rows for unsupported RVTools missing-name placeholders.
			if trimmed := strings.TrimSpace(clusterName); trimmed != "" && trimmed != "VM" {
				if canPersistClusterIDs {
					if err := p.persistClusterID(ctx, clusterName, clusterID); err != nil {
						return nil, fmt.Errorf("persisting ID for cluster %q: %w", clusterName, err)
					}
				} else {
					zap.S().Named("duckdb_parser").Warnw(
						"Skipping cluster ID persistence because an identity lookup failed",
						"cluster", clusterName, "cluster_id", clusterID,
					)
				}
			}
		}
		clusterInventories[clusterID] = *clusterInv
	}

	collectionTime, err := p.CollectionTime(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		zap.S().Named("duckdb_parser").Warnf("Failed to get collection time: %v", err)
	}

	now := time.Now().UTC()
	return &inventory.Inventory{
		VCenterID:      vcenterID,
		VCenter:        vcenterData,
		Clusters:       clusterInventories,
		VCenterVersion: vcenterVersion,
		CreatedAt:      &now,
		CollectionTime: collectionTime,
	}, nil
}

// persistClusterID repairs a missing cluster ID without persisting ambiguous names.
func (p *Parser) persistClusterID(ctx context.Context, name, id string) error {
	var ambiguous bool
	err := p.db.QueryRowContext(ctx, `
        -- cluster ID identity ambiguity
        SELECT COUNT(*) > 1
        FROM (
            SELECT DISTINCT
                COALESCE("Datacenter", '') AS datacenter,
                COALESCE("VI SDK UUID", '') AS vcenter
            FROM vinfo
            WHERE "Cluster" = ?
            LIMIT 2
        ) AS identities
    `, name).Scan(&ambiguous)
	if err != nil {
		zap.S().Named("duckdb_parser").Warnw(
			"Skipping cluster ID persistence because the identity ambiguity check failed",
			"cluster", name, "error", err,
		)
		return nil
	}
	if ambiguous {
		zap.S().Named("duckdb_parser").Warnw(
			"Skipping cluster ID persistence for an ambiguous cluster name",
			"cluster", name,
		)
		return nil
	}
	// Keep placeholder classification aligned with
	// templates/cluster_object_ids_query.go.tmpl; see the consistency test.
	if _, err := p.db.ExecContext(ctx, `
        UPDATE vcluster SET "Object ID" = ?
        WHERE "Name" = ?
          AND regexp_full_match(
              COALESCE("Object ID", ''), '[[:space:]]*(VM)?[[:space:]]*'
          )
    `, id, name); err != nil {
		return fmt.Errorf("updating cluster Object ID: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, `
        INSERT INTO vcluster (
            "Name", "Object ID",
            "DrsEnabled", "DrsDefaultVmBehavior", "DasEnabled"
        )
        SELECT ?, ?, NULL, NULL, NULL
        WHERE NOT EXISTS (
            SELECT 1 FROM vcluster WHERE "Name" = ?
        )
    `, name, id, name); err != nil {
		return fmt.Errorf("inserting cluster row: %w", err)
	}
	return nil
}

// buildInventoryData constructs an InventoryData for a given filter set.
func (p *Parser) buildInventoryData(
	ctx context.Context, filters Filters,
	loadStorage func() (map[string]hostStorageFacts, error),
) (*inventory.InventoryData, error) {
	// Build VMs section
	vms, err := p.buildVMsData(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("building VMs: %w", err)
	}

	// Build Infra section
	infra, err := p.buildInfraData(ctx, filters, loadStorage)
	if err != nil {
		return nil, fmt.Errorf("building infra: %w", err)
	}

	// Build Cluster section (only for cluster-scoped queries)
	var cluster *models.Cluster
	if filters.Cluster != "" {
		clusterData, err := p.buildClusterData(ctx, filters.Cluster)
		if err != nil {
			// Treat cluster features enrichment as non-fatal - continue without cluster data
			zap.S().Named("duckdb_parser").Warnf("Failed to build cluster data for %s, continuing without cluster features: %v", filters.Cluster, err)
		} else {
			cluster = clusterData
		}
	}

	// Convert models.Cluster to inventory.ClusterFeatures if present
	var clusterFeatures *inventory.ClusterFeatures
	if cluster != nil && cluster.ClusterFeatures != nil {
		clusterFeatures = &inventory.ClusterFeatures{
			DrsEnabled: cluster.ClusterFeatures.DrsEnabled,
			DrsMode:    cluster.ClusterFeatures.DrsMode,
			HaEnabled:  cluster.ClusterFeatures.HaEnabled,
		}
	}

	return &inventory.InventoryData{
		VMs:             *vms,
		Infra:           *infra,
		ClusterFeatures: clusterFeatures,
	}, nil
}

// buildClusterData constructs cluster-level information.
// Returns nil cluster data if cluster features are not available (for backward compatibility).
func (p *Parser) buildClusterData(ctx context.Context, clusterName string) (*models.Cluster, error) {
	clusterFeatures, err := p.ClusterFeatures(ctx, clusterName)
	if err != nil {
		// For backward compatibility, if cluster features aren't available,
		// continue without them rather than failing the entire inventory
		zap.S().Named("duckdb_parser").Debugf("Cluster features not available for %s: %v", clusterName, err)
		return nil, nil
	}

	// Create a cluster with the features
	cluster := &models.Cluster{
		Name:            clusterName,
		ClusterFeatures: clusterFeatures,
		Datastores:      []models.Datastore{},
		Hosts:           []models.Host{},
		Networks:        []models.Network{},
	}

	return cluster, nil
}

// buildVMsData constructs the VMs section of InventoryData.
func (p *Parser) buildVMsData(ctx context.Context, filters Filters) (*inventory.VMsData, error) {
	vmsData := &inventory.VMsData{
		PowerStates:              make(map[string]int),
		OSInfo:                   make(map[string]inventory.OSInfo),
		DistributionByCPUTier:    make(map[string]int),
		DistributionByMemoryTier: make(map[string]int),
		DistributionByNICCount:   make(map[string]int),
		DistributionByComplexity: make(map[string]int),
		ComplexityDistribution:   make(map[string]inventory.DiskSizeTierSummary),
		DiskSizeTiers:            make(map[string]inventory.DiskSizeTierSummary),
		DiskComplexityTiers:      make(map[string]inventory.DiskSizeTierSummary),
		DiskTypes:                make(map[string]inventory.DiskTypeSummary),
		MigrationWarnings:        []inventory.MigrationIssue{},
		NotMigratableReasons:     []inventory.MigrationIssue{},
	}

	// Get total VM count
	total, err := p.VMCount(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("getting VM count: %w", err)
	}
	vmsData.Total = total

	// Get power state distribution
	powerStates, err := p.PowerStateCounts(ctx, filters)
	if err == nil {
		vmsData.PowerStates = powerStates
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get power states: %v", err)
	}

	// Get OS distribution
	osSummary, err := p.OsSummary(ctx, filters)
	if err == nil {
		for _, os := range osSummary {
			upgradeRec := ""
			if os.UpgradeRecommendation != nil {
				upgradeRec = *os.UpgradeRecommendation
			}
			vmsData.OSInfo[os.Name] = inventory.OSInfo{
				Count:                 os.Count,
				IsSupported:           os.Supported,
				SupportTier:           inventory.ClassifyOSTier(os.Name),
				MTVStatus:             inventory.ClassifyOSMTVStatus(os.Name),
				UpgradeRecommendation: upgradeRec,
			}
		}
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get OS summary: %v", err)
	}

	// Get migration counts
	migratableCount, err := p.MigratableVMCount(ctx, filters)
	if err == nil {
		vmsData.TotalMigratable = migratableCount
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get migratable count: %v", err)
	}

	migratableWithWarningsCount, err := p.MigratableWithWarningsVMCount(ctx, filters)
	if err == nil {
		vmsData.TotalMigratableWithWarnings = migratableWithWarningsCount
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get migratable with warnings count: %v", err)
	}

	// Get total with shared disk
	totalShared, err := p.VMsWithSharedDisksCount(ctx, filters)
	if err == nil {
		vmsData.TotalWithSharedDisks = totalShared
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get total vms with shared disks: %v", err)
	}

	// Get total with RDM disk
	totalRDM, err := p.VMsWithRDMCount(ctx, filters)
	if err == nil {
		vmsData.TotalWithRDM = totalRDM
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get total vms with RDM: %v", err)
	}

	// Get total with Fault Tolerance enabled
	totalFT, err := p.VMsWithFaultToleranceCount(ctx, filters)
	if err == nil {
		vmsData.TotalWithFaultTolerance = totalFT
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get total vms with fault tolerance: %v", err)
	}

	// Get resource breakdowns
	breakdowns, err := p.ResourceBreakdowns(ctx, filters)
	if err == nil {
		vmsData.CPUCores = breakdowns.CpuCores
		vmsData.RamGB = breakdowns.RamGB
		vmsData.DiskCount = breakdowns.DiskCount
		vmsData.DiskGB = breakdowns.DiskGB
		vmsData.NicCount = breakdowns.NicCount
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get resource breakdowns: %v", err)
	}

	// Get CPU tier distribution
	cpuTiers, err := p.CPUTierDistribution(ctx, filters)
	if err == nil {
		vmsData.DistributionByCPUTier = cpuTiers
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get CPU tier distribution: %v", err)
	}

	// Get memory tier distribution
	memoryTiers, err := p.MemoryTierDistribution(ctx, filters)
	if err == nil {
		vmsData.DistributionByMemoryTier = memoryTiers
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get memory tier distribution: %v", err)
	}

	// Get NIC tier distribution
	nicTiers, err := p.NicTierDistribution(ctx, filters)
	if err == nil {
		vmsData.DistributionByNICCount = nicTiers
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get NIC tier distribution: %v", err)
	}

	// Get complexity distribution
	complexityDist, err := p.ComplexityDistribution(ctx, filters)
	if err == nil {
		vmsData.ComplexityDistribution = complexityDist
		// Backfill the legacy int field from the same result — no extra query needed.
		for level, summary := range complexityDist {
			vmsData.DistributionByComplexity[level] = summary.VMCount
		}
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get complexity distribution: %v", err)
	}

	// Get disk size tier distribution (returns inventory types directly)
	diskSizeTiers, err := p.DiskSizeTierDistribution(ctx, filters)
	if err == nil {
		vmsData.DiskSizeTiers = diskSizeTiers
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get disk size tier distribution: %v", err)
	}

	// Get disk complexity tier distribution
	diskComplexityTiers, err := p.DiskComplexityTierDistribution(ctx, filters)
	if err == nil {
		vmsData.DiskComplexityTiers = diskComplexityTiers
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get disk complexity tier distribution: %v", err)
	}

	// Get disk type summary and convert to map keyed by type
	diskTypeSlice, err := p.DiskTypeSummary(ctx, filters)
	if err == nil {
		for _, dt := range diskTypeSlice {
			vmsData.DiskTypes[dt.Type] = dt
		}
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get disk type summary: %v", err)
	}

	// Get migration issues (returns inventory types directly)
	migrationWarnings, err := p.MigrationIssues(ctx, filters, "Warning")
	if err == nil {
		vmsData.MigrationWarnings = migrationWarnings
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get migration warnings: %v", err)
	}

	notMigratableReasons, err := p.MigrationIssues(ctx, filters, "Critical")
	if err == nil {
		vmsData.NotMigratableReasons = notMigratableReasons
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get critical migration issues: %v", err)
	}

	// Get issues breakdown by category
	issuesBreakdown, err := p.IssuesBreakdown(ctx, filters)
	if err == nil {
		vmsData.IssuesBreakdown = issuesBreakdown
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get issues breakdown: %v", err)
	}

	return vmsData, nil
}

// buildInfraData constructs the Infra section of InventoryData.
func (p *Parser) buildInfraData(
	ctx context.Context, filters Filters,
	loadStorage func() (map[string]hostStorageFacts, error),
) (*inventory.InfraData, error) {
	infraData := &inventory.InfraData{
		Hosts:                 []inventory.Host{},
		HostPowerStates:       make(map[string]int),
		Datastores:            []inventory.Datastore{},
		Networks:              []inventory.Network{},
		ClustersPerDatacenter: []int{},
	}

	// Get hosts
	hostModels, err := p.hosts(ctx, filters, Options{}, loadStorage)
	if err == nil {
		hosts := make([]inventory.Host, 0, len(hostModels))
		standaloneDetected := false
		for _, h := range hostModels {
			if h.Cluster == "" {
				standaloneDetected = true
			}
			hosts = append(hosts, inventory.Host{
				ID:                      h.Id,
				SourceID:                h.StorageSource,
				Datacenter:              h.Datacenter,
				Cluster:                 h.Cluster,
				CpuModel:                h.CpuModel,
				SerialNumber:            h.SerialNumber,
				Vendor:                  h.Vendor,
				Model:                   h.Model,
				CpuCores:                h.CpuCores,
				CpuSockets:              h.CpuSockets,
				MemoryMB:                h.MemoryMB,
				VMotionSupported:        h.VMotionSupported,
				StorageVMotionSupported: h.StorageVMotionSupported,
				StorageAdapters:         h.StorageAdapters,
				StorageLuns:             h.StorageLuns,
				NvmeTopology:            h.NvmeTopology,
			})
		}
		infraData.Hosts = hosts
		infraData.TotalHosts = len(hosts)
		infraData.StandaloneHostsDetected = standaloneDetected
	} else {
		return nil, fmt.Errorf("getting hosts: %w", err)
	}

	// Get host power states
	hostPowerStates, err := p.HostPowerStateCounts(ctx, filters)
	if err == nil {
		infraData.HostPowerStates = hostPowerStates
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get host power states: %v", err)
	}

	// Get datastores
	datastoreModels, err := p.Datastores(ctx, filters, Options{})
	if err == nil {
		datastores := make([]inventory.Datastore, 0, len(datastoreModels))
		for _, d := range datastoreModels {
			datastores = append(datastores, inventory.Datastore{
				StorageArrays:          d.StorageArrays,
				StorageContainerID:     d.StorageContainerID,
				DiskId:                 d.DiskId,
				BackingDeviceIDs:       d.BackingDeviceIDs,
				FilesystemType:         d.FilesystemType,
				FilesystemMajorVersion: d.FilesystemMajorVersion,
				FreeCapacityGB:         d.FreeCapacityGB,
				TotalCapacityGB:        d.TotalCapacityGB,
				Type:                   d.Type,
				StorageProtocol:        inventory.StorageProtocolFromDatastoreType(d.Type),
				VsanSnapshotSupport:    strings.EqualFold(strings.TrimSpace(d.Type), "vsan"),
				HostId:                 d.HostId,
				Model:                  d.Model,
				ProtocolType:           d.ProtocolType,
				Vendor:                 d.Vendor,
				StorageIoConfiguration: &inventory.StorageIoConfiguration{
					Enabled:                 d.SiocEnabled,
					CongestionThreshold:     d.SiocThreshold,
					CongestionThresholdMode: d.SiocMode,
					PercentOfPeakThroughput: d.SiocPercent,
				},
			})
		}
		infraData.Datastores = datastores
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get datastores: %v", err)
	}

	// Get networks
	networkModels, err := p.Networks(ctx, filters, Options{})
	if err != nil {
		zap.S().Named("duckdb_parser").Warnf("Failed to get networks: %v", err)
	}

	// Get VM count by network for enrichment
	vmCountByNetwork, err := p.VMCountByNetwork(ctx, filters)
	if err == nil && networkModels != nil {
		networks := make([]inventory.Network, 0, len(vmCountByNetwork))
		for _, n := range networkModels {
			// Only include networks that have VMs in the filtered set
			if count, ok := vmCountByNetwork[n.Name]; ok {
				networks = append(networks, inventory.Network{
					Name:     n.Name,
					Type:     n.Type,
					Dvswitch: n.Dvswitch,
					VlanId:   n.VlanId,
					VmsCount: count,
				})
			}
		}
		infraData.Networks = networks
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get VM count by network: %v", err)
	}

	// Get datacenter count and clusters per datacenter
	// For per-cluster inventories, use fixed values (1 datacenter, 1 cluster)
	if filters.Cluster != "" {
		// Per-cluster: always 1 datacenter with 1 cluster
		infraData.TotalDatacenters = 1
		infraData.ClustersPerDatacenter = []int{1}
	} else {
		// vCenter level: get actual counts
		datacenterCount, err := p.DatacenterCount(ctx)
		if err == nil {
			infraData.TotalDatacenters = datacenterCount
		} else {
			zap.S().Named("duckdb_parser").Warnf("Failed to get datacenter count: %v", err)
		}
		clustersPerDC, err := p.ClustersPerDatacenter(ctx)
		if err == nil {
			infraData.ClustersPerDatacenter = clustersPerDC
		} else {
			zap.S().Named("duckdb_parser").Warnf("Failed to get clusters per datacenter: %v", err)
		}
	}

	// Calculate overcommitment ratios (rounded to 2 decimal places)
	allocatedVCPUs, err := p.AllocatedVCPUs(ctx, filters)
	if err == nil {
		totalHostCPUs, err := p.TotalHostCPUCores(ctx, filters)
		if err == nil && totalHostCPUs > 0 {
			ratio := util.Round(float64(allocatedVCPUs) / float64(totalHostCPUs))
			infraData.CPUOverCommitment = &ratio
		} else {
			zap.S().Named("duckdb_parser").Warnf("Failed to get total host CPUs: %v", err)
		}
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get allocated vCPUs: %v", err)
	}

	allocatedMemoryMB, err := p.AllocatedMemoryMB(ctx, filters)
	if err == nil {
		totalHostMemoryMB, err := p.TotalHostMemoryMB(ctx, filters)
		if err == nil && totalHostMemoryMB > 0 {
			ratio := util.Round(float64(allocatedMemoryMB) / float64(totalHostMemoryMB))
			infraData.MemoryOverCommitment = &ratio
		} else {
			zap.S().Named("duckdb_parser").Warnf("Failed to get total host memory: %v", err)
		}
	} else {
		zap.S().Named("duckdb_parser").Warnf("Failed to get allocated memory: %v", err)
	}

	return infraData, nil
}

// resolveClusterID determines the cluster ID from vCluster Object ID or generates one.
func resolveClusterID(clusterName string, objectIDs, datacenters map[string]string, vcenterID string) string {
	// Use Object ID from vCluster sheet if available
	if objectID, exists := objectIDs[clusterName]; exists {
		zap.S().Named("duckdb_parser").Debugf("Using vCluster Object ID for '%s' -> '%s'", clusterName, objectID)
		return objectID
	}

	// Fallback: generate anonymous cluster ID
	datacenter := datacenters[clusterName]
	clusterID := generateClusterID(clusterName, datacenter, vcenterID)
	zap.S().Named("duckdb_parser").Warnf("Cluster '%s' not found in vCluster sheet, generated ID: %s", clusterName, clusterID)
	return clusterID
}

// generateClusterID creates a consistent anonymized cluster ID.
// Format: cluster-{first16hexchars} matching the old implementation.
// Duplicated as SQL in templates/ingest_sqlite.go.tmpl (INSERT INTO vcluster); keep in sync.
// Guarded by TestIngestSqlite_PopulatesVCluster.
func generateClusterID(clusterName, datacenterName, vcenterUUID string) string {
	// Combine all identifying info for uniqueness
	// Include vcenterUUID to avoid collisions across vCenters
	combined := fmt.Sprintf("%s:%s:%s", vcenterUUID, datacenterName, clusterName)
	hash := sha256.Sum256([]byte(combined))

	// Return as cluster-{first16hexchars}
	return fmt.Sprintf("cluster-%x", hash[:8])
}
