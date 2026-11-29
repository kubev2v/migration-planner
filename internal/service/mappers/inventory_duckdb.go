package mappers

import (
	"math"
	"regexp"
	"strings"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/pkg/inventory"
)

// InventoryFromDuckDB converts a parsed DuckDB inventory to the service model.
func InventoryFromDuckDB(inv *inventory.Inventory) *svcmodel.Inventory {
	clusters := make(map[string]svcmodel.InventoryData)
	for clusterID, data := range inv.Clusters {
		clusters[clusterID] = inventoryDataFromDuckDB(&data)
	}

	result := &svcmodel.Inventory{
		VcenterId:      inv.VCenterID,
		Clusters:       clusters,
		VcenterVersion: &inv.VCenterVersion,
		CreatedAt:      inv.CreatedAt,
		CollectionTime: inv.CollectionTime,
	}
	if inv.VCenter != nil {
		vcenter := inventoryDataFromDuckDB(inv.VCenter)
		result.Vcenter = &vcenter
	}

	return result
}

func inventoryDataFromDuckDB(d *inventory.InventoryData) svcmodel.InventoryData {
	result := svcmodel.InventoryData{
		Vms:   vmsFromDuckDB(&d.VMs),
		Infra: infraFromDuckDB(&d.Infra),
	}
	result.Infra.VmsPerHostAverage = vmsPerHostAverage(d.VMs.Total, d.Infra.TotalHosts)

	if d.ClusterFeatures != nil {
		clusterFeatures := svcmodel.ClusterFeatures{
			DrsEnabled: d.ClusterFeatures.DrsEnabled,
			HaEnabled:  d.ClusterFeatures.HaEnabled,
		}

		// Map DrsMode string to enum type
		if d.ClusterFeatures.DrsMode != nil {
			normalized := strings.ToLower(strings.TrimSpace(*d.ClusterFeatures.DrsMode))
			switch normalized {
			case "fullyautomated", "fully automated":
				mode := svcmodel.ClusterFeaturesDrsModeFullyAutomated
				clusterFeatures.DrsMode = &mode
			case "partiallyautomated", "partially automated":
				mode := svcmodel.ClusterFeaturesDrsModePartiallyAutomated
				clusterFeatures.DrsMode = &mode
			case "manual":
				mode := svcmodel.ClusterFeaturesDrsModeManual
				clusterFeatures.DrsMode = &mode
			default:
				mode := svcmodel.ClusterFeaturesDrsModeNone
				clusterFeatures.DrsMode = &mode
			}
		}

		result.ClusterFeatures = &clusterFeatures
	}

	if d.ClusterUtilization != nil {
		util := svcmodel.ClusterUtilization{
			CpuAvg:     d.ClusterUtilization.CpuAvg,
			CpuP95:     d.ClusterUtilization.CpuP95,
			CpuMax:     d.ClusterUtilization.CpuMax,
			MemAvg:     d.ClusterUtilization.MemAvg,
			MemP95:     d.ClusterUtilization.MemP95,
			MemMax:     d.ClusterUtilization.MemMax,
			Confidence: d.ClusterUtilization.Confidence,
		}
		result.ClusterUtilization = &util
	}

	return result
}

func vmsFromDuckDB(v *inventory.VMsData) svcmodel.VMs {
	osInfo := make(map[string]svcmodel.OsInfo)
	for name, os := range v.OSInfo {
		tier := svcmodel.OsInfoSupportTier(os.SupportTier)
		info := svcmodel.OsInfo{
			Count:       os.Count,
			Supported:   os.IsSupported,
			SupportTier: &tier,
		}
		if os.MTVStatus != "" {
			status := svcmodel.OsInfoMtvStatus(os.MTVStatus)
			info.MtvStatus = &status
		}
		if os.UpgradeRecommendation != "" {
			rec := os.UpgradeRecommendation
			info.UpgradeRecommendation = &rec
		}
		osInfo[name] = info
	}

	diskSizeTiers := make(map[string]svcmodel.DiskSizeTierSummary)
	for tier, summary := range v.DiskSizeTiers {
		diskSizeTiers[tier] = svcmodel.DiskSizeTierSummary{
			VmCount:     summary.VMCount,
			TotalSizeTB: summary.TotalSizeTB,
		}
	}

	var diskComplexityTierPtr *map[string]svcmodel.DiskSizeTierSummary
	if len(v.DiskComplexityTiers) > 0 {
		m := make(map[string]svcmodel.DiskSizeTierSummary, len(v.DiskComplexityTiers))
		for tier, summary := range v.DiskComplexityTiers {
			m[tier] = svcmodel.DiskSizeTierSummary{
				VmCount:     summary.VMCount,
				TotalSizeTB: summary.TotalSizeTB,
			}
		}
		diskComplexityTierPtr = &m
	}

	diskTypes := make(map[string]svcmodel.DiskTypeSummary)
	for diskType, summary := range v.DiskTypes {
		diskTypes[diskType] = svcmodel.DiskTypeSummary{
			VmCount:     summary.VMCount,
			TotalSizeTB: summary.TotalSizeTB,
		}
	}

	complexityDist := make(map[string]svcmodel.DiskSizeTierSummary, len(v.ComplexityDistribution))
	for level, summary := range v.ComplexityDistribution {
		complexityDist[level] = svcmodel.DiskSizeTierSummary{
			VmCount:     summary.VMCount,
			TotalSizeTB: summary.TotalSizeTB,
		}
	}

	migrationWarnings := make([]svcmodel.MigrationIssue, 0, len(v.MigrationWarnings))
	for _, w := range v.MigrationWarnings {
		id := w.ID
		migrationWarnings = append(migrationWarnings, svcmodel.MigrationIssue{
			Id:         &id,
			Label:      w.Label,
			Assessment: w.Assessment,
			Count:      w.Count,
		})
	}

	notMigratableReasons := make([]svcmodel.MigrationIssue, 0, len(v.NotMigratableReasons))
	for _, c := range v.NotMigratableReasons {
		id := c.ID
		notMigratableReasons = append(notMigratableReasons, svcmodel.MigrationIssue{
			Id:         &id,
			Label:      c.Label,
			Assessment: c.Assessment,
			Count:      c.Count,
		})
	}

	nicCount := svcmodel.VMResourceBreakdown{
		Total:                          v.NicCount.Total,
		TotalForMigratable:             v.NicCount.TotalForMigratable,
		TotalForMigratableWithWarnings: v.NicCount.TotalForMigratableWithWarnings,
		TotalForNotMigratable:          v.NicCount.TotalForNotMigratable,
	}

	migratableWithWarnings := v.TotalMigratableWithWarnings
	totalWithSharedDisks := v.TotalWithSharedDisks
	totalWithRDM := v.TotalWithRDM
	totalWithFaultTolerance := v.TotalWithFaultTolerance

	return svcmodel.VMs{
		Total:                       v.Total,
		TotalMigratable:             v.TotalMigratable,
		TotalMigratableWithWarnings: &migratableWithWarnings,
		TotalWithSharedDisks:        &totalWithSharedDisks,
		TotalWithRDM:                &totalWithRDM,
		TotalWithFaultTolerance:     &totalWithFaultTolerance,
		PowerStates:                 v.PowerStates,
		OsInfo:                      &osInfo,
		CpuCores: svcmodel.VMResourceBreakdown{
			Total:                          v.CPUCores.Total,
			TotalForMigratable:             v.CPUCores.TotalForMigratable,
			TotalForMigratableWithWarnings: v.CPUCores.TotalForMigratableWithWarnings,
			TotalForNotMigratable:          v.CPUCores.TotalForNotMigratable,
		},
		RamGB: svcmodel.VMResourceBreakdown{
			Total:                          v.RamGB.Total,
			TotalForMigratable:             v.RamGB.TotalForMigratable,
			TotalForMigratableWithWarnings: v.RamGB.TotalForMigratableWithWarnings,
			TotalForNotMigratable:          v.RamGB.TotalForNotMigratable,
		},
		DiskCount: svcmodel.VMResourceBreakdown{
			Total:                          v.DiskCount.Total,
			TotalForMigratable:             v.DiskCount.TotalForMigratable,
			TotalForMigratableWithWarnings: v.DiskCount.TotalForMigratableWithWarnings,
			TotalForNotMigratable:          v.DiskCount.TotalForNotMigratable,
		},
		DiskGB: svcmodel.VMResourceBreakdown{
			Total:                          v.DiskGB.Total,
			TotalForMigratable:             v.DiskGB.TotalForMigratable,
			TotalForMigratableWithWarnings: v.DiskGB.TotalForMigratableWithWarnings,
			TotalForNotMigratable:          v.DiskGB.TotalForNotMigratable,
		},
		NicCount:                 &nicCount,
		DistributionByCpuTier:    &v.DistributionByCPUTier,
		DistributionByMemoryTier: &v.DistributionByMemoryTier,
		DistributionByNicCount:   &v.DistributionByNICCount,
		DistributionByComplexity: &v.DistributionByComplexity,
		ComplexityDistribution:   &complexityDist,
		DiskSizeTier:             &diskSizeTiers,
		DiskComplexityTier:       diskComplexityTierPtr,
		DiskTypes:                &diskTypes,
		MigrationWarnings:        migrationWarnings,
		NotMigratableReasons:     notMigratableReasons,
		IssuesBreakdown: &svcmodel.IssuesBreakdown{
			Critical:    v.IssuesBreakdown.Critical,
			Warning:     v.IssuesBreakdown.Warning,
			Information: v.IssuesBreakdown.Information,
			Advisory:    v.IssuesBreakdown.Advisory,
			Error:       v.IssuesBreakdown.Error,
		},
	}
}

func infraFromDuckDB(i *inventory.InfraData) svcmodel.Infra {
	hosts := make([]svcmodel.Host, 0, len(i.Hosts))
	for _, h := range i.Hosts {
		host := svcmodel.Host{
			Vendor:       h.Vendor,
			Model:        h.Model,
			Datacenter:   optionalStorageString(h.Datacenter),
			Cluster:      optionalStorageString(h.Cluster),
			CpuModel:     optionalStorageString(h.CpuModel),
			SerialNumber: optionalStorageString(h.SerialNumber),
		}
		if h.ID != "" {
			id := h.ID
			host.Id = &id
		}
		if h.CpuCores > 0 {
			cores := h.CpuCores
			host.CpuCores = &cores
		}
		if h.CpuSockets > 0 {
			cpus := h.CpuSockets
			host.CpuSockets = &cpus
		}
		if h.MemoryMB > 0 {
			mem := int64(h.MemoryMB)
			host.MemoryMB = &mem
		}
		host.VmotionSupported = h.VMotionSupported
		host.StorageVmotionSupported = h.StorageVMotionSupported

		if len(h.StorageAdapters) > 0 {
			adapters := make([]svcmodel.HostStorageAdapter, 0, len(h.StorageAdapters))
			for _, a := range h.StorageAdapters {
				adapters = append(adapters, svcmodel.HostStorageAdapter{
					Device: optionalStorageString(a.Device), Key: optionalStorageString(a.Key),
					Type: optionalStorageString(a.Type), Protocol: optionalStorageString(a.Protocol),
					Model: optionalStorageString(a.Model), Driver: optionalStorageString(a.Driver),
					NodeWwn: optionalStorageString(a.NodeWWN), PortWwn: optionalStorageString(a.PortWWN),
				})
			}
			host.StorageAdapters = &adapters
		}
		if len(h.StorageLuns) > 0 {
			luns := make([]svcmodel.HostStorageLun, 0, len(h.StorageLuns))
			for _, l := range h.StorageLuns {
				lun := svcmodel.HostStorageLun{
					CanonicalName: optionalStorageString(l.CanonicalName), Key: optionalStorageString(l.Key),
					LunUuid: optionalStorageString(l.LunUUID), Vendor: optionalStorageString(l.Vendor),
					Model: optionalStorageString(l.Model),
				}
				if len(l.AdapterDevices) > 0 {
					devices := append([]string(nil), l.AdapterDevices...)
					lun.AdapterDevices = &devices
				}
				lun.Multipath = multipathFromDuckDB(l.Multipath)
				luns = append(luns, lun)
			}
			host.StorageLuns = &luns
		}
		host.VcenterId = optionalStorageString(h.SourceID)
		host.NvmeTopology = nvmeTopologyFromDuckDB(h.NvmeTopology)
		hosts = append(hosts, host)
	}

	datastores := make([]svcmodel.Datastore, 0, len(i.Datastores))
	for _, d := range i.Datastores {
		vsanSnapshotSupport := d.VsanSnapshotSupport
		ds := svcmodel.Datastore{
			DiskId:                  d.DiskId,
			FreeCapacityGB:          int(d.FreeCapacityGB),
			TotalCapacityGB:         int(d.TotalCapacityGB),
			Type:                    d.Type,
			VsanSnapshotSupport:     &vsanSnapshotSupport,
			HardwareAcceleratedMove: false, // Always false to match old behavior
			Model:                   d.Model,
			ProtocolType:            d.ProtocolType,
			Vendor:                  d.Vendor,
		}
		if len(d.StorageArrays) > 0 {
			arrays := make([]svcmodel.StorageArray, 0, len(d.StorageArrays))
			for _, a := range d.StorageArrays {
				arrays = append(arrays, svcmodel.StorageArray{
					Uuid: optionalStorageString(a.UUID), Name: optionalStorageString(a.Name),
					VendorId: optionalStorageString(a.VendorID), ModelId: optionalStorageString(a.ModelID),
				})
			}
			ds.StorageArrays = &arrays
		}
		ds.StorageContainerId = optionalStorageString(d.StorageContainerID)
		if d.FilesystemType != "" {
			filesystemType := d.FilesystemType
			ds.FilesystemType = &filesystemType
		}
		if d.FilesystemMajorVersion > 0 {
			filesystemMajorVersion := d.FilesystemMajorVersion
			ds.FilesystemMajorVersion = &filesystemMajorVersion
		}
		if len(d.BackingDeviceIDs) > 0 {
			backingDeviceIDs := append([]string(nil), d.BackingDeviceIDs...)
			ds.BackingDeviceIds = &backingDeviceIDs
		}
		if d.StorageProtocol != "" {
			storageProtocol := svcmodel.DatastoreStorageProtocol(d.StorageProtocol)
			ds.StorageProtocol = &storageProtocol
		}
		if d.HostId != "" {
			hostId := d.HostId
			ds.HostId = &hostId
		}
		if d.StorageIoConfiguration != nil {
			enabled := d.StorageIoConfiguration.Enabled
			congestion := d.StorageIoConfiguration.CongestionThreshold
			mode := svcmodel.StorageIoConfigurationCongestionThresholdMode(d.StorageIoConfiguration.CongestionThresholdMode)
			percent := d.StorageIoConfiguration.PercentOfPeakThroughput
			ds.StorageIoConfiguration = &svcmodel.StorageIoConfiguration{
				Enabled:                 &enabled,
				CongestionThreshold:     &congestion,
				CongestionThresholdMode: &mode,
				PercentOfPeakThroughput: &percent,
			}
		}
		anonymizeNFSDatastore(&ds)
		datastores = append(datastores, ds)
	}

	networks := make([]svcmodel.Network, 0, len(i.Networks))
	for _, n := range i.Networks {
		net := svcmodel.Network{
			Name: n.Name,
			Type: svcmodel.NetworkType(n.Type),
		}
		if n.Dvswitch != "" {
			dvs := n.Dvswitch
			net.Dvswitch = &dvs
		}
		if n.VlanId != "" {
			vlan := n.VlanId
			net.VlanId = &vlan
		}
		if n.VmsCount > 0 {
			count := n.VmsCount
			net.VmsCount = &count
		}
		networks = append(networks, net)
	}

	infra := svcmodel.Infra{
		Hosts:                &hosts,
		HostPowerStates:      i.HostPowerStates,
		Datastores:           datastores,
		Networks:             networks,
		TotalHosts:           i.TotalHosts,
		CpuOverCommitment:    i.CPUOverCommitment,
		MemoryOverCommitment: i.MemoryOverCommitment,
	}

	standaloneHostsDetected := i.StandaloneHostsDetected
	infra.StandaloneHostsDetected = &standaloneHostsDetected

	if i.TotalDatacenters > 0 {
		dc := i.TotalDatacenters
		infra.TotalDatacenters = &dc
	}
	if len(i.ClustersPerDatacenter) > 0 {
		infra.ClustersPerDatacenter = &i.ClustersPerDatacenter
	}

	return infra
}

func multipathFromDuckDB(m *inventory.HostStorageMultipath) *svcmodel.HostStorageMultipath {
	if m == nil {
		return nil
	}

	result := &svcmodel.HostStorageMultipath{
		LogicalUnitId:          optionalStorageString(m.LogicalUnitID),
		LogicalUnitKey:         optionalStorageString(m.LogicalUnitKey),
		Policy:                 optionalStorageString(m.Policy),
		PreferredPath:          optionalStorageString(m.PreferredPath),
		StorageArrayTypePolicy: optionalStorageString(m.StorageArrayTypePolicy),
		PathSource:             optionalStorageString(m.PathSource),
	}
	if m.Paths == nil {
		return result
	}

	paths := make([]svcmodel.HostStoragePath, 0, len(m.Paths))
	for _, p := range m.Paths {
		path := svcmodel.HostStoragePath{
			Key:           optionalStorageString(p.Key),
			Name:          optionalStorageString(p.Name),
			LunRef:        optionalStorageString(p.LUNRef),
			AdapterKey:    optionalStorageString(p.AdapterKey),
			AdapterDevice: optionalStorageString(p.AdapterDevice),
			State:         optionalStorageString(p.State),
			SystemState:   optionalStorageString(p.SystemState),
			LegacyState:   optionalStorageString(p.LegacyState),
			IsWorkingPath: p.IsWorkingPath,
		}
		if p.Slot > 0 {
			path.Slot = &p.Slot
		}
		target := p.TargetTransport
		if target != nil {
			// The published inventory is also uploaded to Planner. IP addresses,
			// initiator/target names and MACs stay in the collection database.
			path.TargetTransport = &svcmodel.HostStorageTarget{
				Type:     optionalStorageString(target.Type),
				Protocol: optionalStorageString(target.Protocol),
				NodeWwn:  optionalStorageString(target.NodeWWN),
				PortWwn:  optionalStorageString(target.PortWWN),
				VlanId:   target.VLANID,
			}
		}
		paths = append(paths, path)
	}
	count := len(paths)
	result.Paths = &paths
	result.ReportedPathCount = &count
	return result
}

func nvmeTopologyFromDuckDB(interfaces []inventory.HostNvmeInterface) *[]svcmodel.HostNvmeInterface {
	if len(interfaces) == 0 {
		return nil
	}

	result := make([]svcmodel.HostNvmeInterface, 0, len(interfaces))
	for _, iface := range interfaces {
		mapped := svcmodel.HostNvmeInterface{
			Key:        optionalStorageString(iface.Key),
			AdapterKey: optionalStorageString(iface.AdapterKey),
		}
		if iface.ConnectedControllers != nil {
			controllers := make([]svcmodel.HostNvmeController, 0, len(iface.ConnectedControllers))
			for _, c := range iface.ConnectedControllers {
				controller := svcmodel.HostNvmeController{
					Key:              optionalStorageString(c.Key),
					Name:             optionalStorageString(c.Name),
					AdapterKey:       optionalStorageString(c.AdapterKey),
					ControllerNumber: &c.ControllerNumber,
					TransportType:    optionalStorageString(c.TransportType),
					VendorId:         optionalStorageString(c.VendorID),
					Model:            optionalStorageString(c.Model),
					FirmwareVersion:  optionalStorageString(c.FirmwareVersion),
				}
				if c.Namespaces != nil {
					namespaces := make([]svcmodel.HostNvmeNamespace, 0, len(c.Namespaces))
					for _, n := range c.Namespaces {
						namespaces = append(namespaces, svcmodel.HostNvmeNamespace{
							Key:              optionalStorageString(n.Key),
							Name:             optionalStorageString(n.Name),
							Id:               &n.ID,
							BlockSize:        &n.BlockSize,
							CapacityInBlocks: &n.CapacityInBlocks,
						})
					}
					controller.Namespaces = &namespaces
				}
				controllers = append(controllers, controller)
			}
			mapped.ConnectedControllers = &controllers
		}
		result = append(result, mapped)
	}
	return &result
}

// anonymizeNFSDatastore redacts NFS datastore identifiers that carry a server
// address or export path (for example "10.46.29.166 /nfs-data/exports" or
// "server:/export"), which may contain sensitive information. Plain datastore
// names are kept. The protocol label ("NFS"/"NFS41") is not sensitive and is
// never redacted.
func anonymizeNFSDatastore(ds *svcmodel.Datastore) {
	if strings.EqualFold(ds.Type, "NFS") && nfsDiskIdIsAddressLike(ds.DiskId) {
		ds.DiskId = "N/A"
	}
}

// ipv4Pattern matches a bare IPv4 address, which RVTools reports as the NFS
// datastore address when no export path is included.
var ipv4Pattern = regexp.MustCompile(`^(\d{1,3}\.){3}\d{1,3}$`)

// nfsDiskIdIsAddressLike reports whether a datastore identifier looks like a
// server address or export path rather than a datastore name. vSphere datastore
// names cannot contain ":" or "/", so those characters identify an address.
func nfsDiskIdIsAddressLike(diskId string) bool {
	if strings.ContainsAny(diskId, ":/") {
		return true
	}
	return ipv4Pattern.MatchString(strings.TrimSpace(diskId))
}

// vmsPerHostAverage returns the average VM density per host, rounded to 2
// decimals. Returns nil when there are no hosts (division undefined).
func vmsPerHostAverage(totalVMs, totalHosts int) *float64 {
	if totalHosts <= 0 {
		return nil
	}
	avg := math.Round(float64(totalVMs*100)/float64(totalHosts)) / 100
	return &avg
}

func optionalStorageString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
