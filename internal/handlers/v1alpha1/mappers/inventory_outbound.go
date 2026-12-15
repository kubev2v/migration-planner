package mappers

import (
	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	svcmodel "github.com/kubev2v/migration-planner/internal/model"
)

// This file holds the field-by-field converters from the service-layer domain
// inventory tree to the API model (api/v1alpha1). Each domain struct has an
// explicit conversion function. Primitive fields share the same underlying
// types as the API model and are copied directly; named types are converted.

// InventoryToAPI converts the domain Inventory to the API Inventory.
func InventoryToAPI(inv svcmodel.Inventory) api.Inventory {
	result := api.Inventory{
		CollectionTime: inv.CollectionTime,
		CreatedAt:      inv.CreatedAt,
		VcenterId:      inv.VcenterId,
		VcenterVersion: inv.VcenterVersion,
	}
	if inv.Clusters != nil {
		result.Clusters = make(map[string]api.InventoryData, len(inv.Clusters))
		for id, cluster := range inv.Clusters {
			result.Clusters[id] = inventoryDataToAPI(cluster)
		}
	}
	if inv.Vcenter != nil {
		vcenter := inventoryDataToAPI(*inv.Vcenter)
		result.Vcenter = &vcenter
	}
	return result
}

func ClusterInventoryToAPI(d svcmodel.InventoryData) api.InventoryData {
	result := inventoryDataToAPI(d)
	normalizeInventoryData(&result)
	return result
}

func inventoryDataToAPI(d svcmodel.InventoryData) api.InventoryData {
	result := api.InventoryData{
		Infra: infraToAPI(d.Infra),
		Vms:   vmsToAPI(d.Vms),
	}
	if d.ClusterFeatures != nil {
		features := clusterFeaturesToAPI(*d.ClusterFeatures)
		result.ClusterFeatures = &features
	}
	if d.ClusterUtilization != nil {
		utilization := clusterUtilizationToAPI(*d.ClusterUtilization)
		result.ClusterUtilization = &utilization
	}
	if d.Vcenter != nil {
		vcenter := vcenterToAPI(*d.Vcenter)
		result.Vcenter = &vcenter
	}
	return result
}

func clusterFeaturesToAPI(c svcmodel.ClusterFeatures) api.ClusterFeatures {
	result := api.ClusterFeatures{
		DrsEnabled: c.DrsEnabled,
		HaEnabled:  c.HaEnabled,
	}
	if c.DrsMode != nil {
		mode := api.ClusterFeaturesDrsMode(*c.DrsMode)
		result.DrsMode = &mode
	}
	return result
}

func clusterUtilizationToAPI(c svcmodel.ClusterUtilization) api.ClusterUtilization {
	return api.ClusterUtilization{
		Confidence: c.Confidence,
		CpuAvg:     c.CpuAvg,
		CpuMax:     c.CpuMax,
		CpuP95:     c.CpuP95,
		MemAvg:     c.MemAvg,
		MemMax:     c.MemMax,
		MemP95:     c.MemP95,
	}
}

func infraToAPI(i svcmodel.Infra) api.Infra {
	result := api.Infra{
		ClustersPerDatacenter:   i.ClustersPerDatacenter,
		CpuOverCommitment:       i.CpuOverCommitment,
		HostPowerStates:         i.HostPowerStates,
		MemoryOverCommitment:    i.MemoryOverCommitment,
		StandaloneHostsDetected: i.StandaloneHostsDetected,
		TotalDatacenters:        i.TotalDatacenters,
		TotalClusters:           i.TotalClusters,
		TotalHosts:              i.TotalHosts,
		VmsPerHostAverage:       i.VmsPerHostAverage,
	}
	if i.Datastores != nil {
		result.Datastores = make([]api.Datastore, len(i.Datastores))
		for index, datastore := range i.Datastores {
			result.Datastores[index] = datastoreToAPI(datastore)
		}
	}
	if i.Hosts != nil {
		var hosts []api.Host
		if *i.Hosts != nil {
			hosts = make([]api.Host, len(*i.Hosts))
			for index, host := range *i.Hosts {
				hosts[index] = hostToAPI(host)
			}
		}
		result.Hosts = &hosts
	}
	if i.Networks != nil {
		result.Networks = make([]api.Network, len(i.Networks))
		for index, network := range i.Networks {
			result.Networks[index] = networkToAPI(network)
		}
	}
	return result
}

func vcenterToAPI(v svcmodel.VCenter) api.VCenter {
	return api.VCenter{Id: v.Id}
}

func vmsToAPI(v svcmodel.VMs) api.VMs {
	result := api.VMs{
		CpuCores:                    vmResourceBreakdownToAPI(v.CpuCores),
		DiskCount:                   vmResourceBreakdownToAPI(v.DiskCount),
		DiskGB:                      vmResourceBreakdownToAPI(v.DiskGB),
		DistributionByCpuTier:       v.DistributionByCpuTier,
		DistributionByMemoryTier:    v.DistributionByMemoryTier,
		DistributionByNicCount:      v.DistributionByNicCount,
		PowerStates:                 v.PowerStates,
		RamGB:                       vmResourceBreakdownToAPI(v.RamGB),
		Total:                       v.Total,
		TotalMigratable:             v.TotalMigratable,
		TotalMigratableWithWarnings: v.TotalMigratableWithWarnings,
		TotalWithFaultTolerance:     v.TotalWithFaultTolerance,
		TotalWithRDM:                v.TotalWithRDM,
		TotalWithSharedDisks:        v.TotalWithSharedDisks,
	}
	if v.ComplexityDistribution != nil {
		var distribution map[string]api.DiskSizeTierSummary
		if *v.ComplexityDistribution != nil {
			distribution = make(map[string]api.DiskSizeTierSummary, len(*v.ComplexityDistribution))
			for tier, summary := range *v.ComplexityDistribution {
				distribution[tier] = diskSizeTierSummaryToAPI(summary)
			}
		}
		result.ComplexityDistribution = &distribution
	}
	if v.DiskComplexityTier != nil {
		var tiers map[string]api.DiskSizeTierSummary
		if *v.DiskComplexityTier != nil {
			tiers = make(map[string]api.DiskSizeTierSummary, len(*v.DiskComplexityTier))
			for tier, summary := range *v.DiskComplexityTier {
				tiers[tier] = diskSizeTierSummaryToAPI(summary)
			}
		}
		result.DiskComplexityTier = &tiers
	}
	if v.DiskSizeTier != nil {
		var tiers map[string]api.DiskSizeTierSummary
		if *v.DiskSizeTier != nil {
			tiers = make(map[string]api.DiskSizeTierSummary, len(*v.DiskSizeTier))
			for tier, summary := range *v.DiskSizeTier {
				tiers[tier] = diskSizeTierSummaryToAPI(summary)
			}
		}
		result.DiskSizeTier = &tiers
	}
	if v.DiskTypes != nil {
		var types map[string]api.DiskTypeSummary
		if *v.DiskTypes != nil {
			types = make(map[string]api.DiskTypeSummary, len(*v.DiskTypes))
			for diskType, summary := range *v.DiskTypes {
				types[diskType] = diskTypeSummaryToAPI(summary)
			}
		}
		result.DiskTypes = &types
	}
	if v.IssuesBreakdown != nil {
		issues := issuesBreakdownToAPI(*v.IssuesBreakdown)
		result.IssuesBreakdown = &issues
	}
	if v.MigrationWarnings != nil {
		result.MigrationWarnings = make([]api.MigrationIssue, len(v.MigrationWarnings))
		for index, warning := range v.MigrationWarnings {
			result.MigrationWarnings[index] = migrationIssueToAPI(warning)
		}
	}
	if v.NicCount != nil {
		count := vmResourceBreakdownToAPI(*v.NicCount)
		result.NicCount = &count
	}
	if v.NotMigratableReasons != nil {
		result.NotMigratableReasons = make([]api.MigrationIssue, len(v.NotMigratableReasons))
		for index, reason := range v.NotMigratableReasons {
			result.NotMigratableReasons[index] = migrationIssueToAPI(reason)
		}
	}
	if v.OsInfo != nil {
		var info map[string]api.OsInfo
		if *v.OsInfo != nil {
			info = make(map[string]api.OsInfo, len(*v.OsInfo))
			for name, os := range *v.OsInfo {
				info[name] = osInfoToAPI(os)
			}
		}
		result.OsInfo = &info
	}
	return result
}

func datastoreToAPI(d svcmodel.Datastore) api.Datastore {
	result := api.Datastore{
		StorageContainerId:      d.StorageContainerId,
		BackingDeviceIds:        d.BackingDeviceIds,
		FilesystemMajorVersion:  d.FilesystemMajorVersion,
		FilesystemType:          d.FilesystemType,
		DiskId:                  d.DiskId,
		FreeCapacityGB:          d.FreeCapacityGB,
		HardwareAcceleratedMove: d.HardwareAcceleratedMove,
		HostId:                  d.HostId,
		Model:                   d.Model,
		ProtocolType:            d.ProtocolType,
		TotalCapacityGB:         d.TotalCapacityGB,
		Type:                    d.Type,
		Vendor:                  d.Vendor,
		VsanSnapshotSupport:     d.VsanSnapshotSupport,
	}
	if d.StorageArrays != nil {
		arrays := make([]api.StorageArray, 0, len(*d.StorageArrays))
		for _, a := range *d.StorageArrays {
			arrays = append(arrays, api.StorageArray{
				Uuid: a.Uuid, Name: a.Name, VendorId: a.VendorId, ModelId: a.ModelId,
			})
		}
		result.StorageArrays = &arrays
	}
	if d.StorageIoConfiguration != nil {
		configuration := storageIoConfigurationToAPI(*d.StorageIoConfiguration)
		result.StorageIoConfiguration = &configuration
	}
	if d.StorageProtocol != nil {
		protocol := api.DatastoreStorageProtocol(*d.StorageProtocol)
		result.StorageProtocol = &protocol
	}
	return result
}

func storageIoConfigurationToAPI(s svcmodel.StorageIoConfiguration) api.StorageIoConfiguration {
	result := api.StorageIoConfiguration{
		CongestionThreshold:     s.CongestionThreshold,
		Enabled:                 s.Enabled,
		PercentOfPeakThroughput: s.PercentOfPeakThroughput,
	}
	if s.CongestionThresholdMode != nil {
		mode := api.StorageIoConfigurationCongestionThresholdMode(*s.CongestionThresholdMode)
		result.CongestionThresholdMode = &mode
	}
	return result
}

func hostToAPI(h svcmodel.Host) api.Host {
	result := api.Host{
		Datacenter:              h.Datacenter,
		Cluster:                 h.Cluster,
		CpuModel:                h.CpuModel,
		SerialNumber:            h.SerialNumber,
		CpuCores:                h.CpuCores,
		CpuSockets:              h.CpuSockets,
		Id:                      h.Id,
		VcenterId:               h.VcenterId,
		MemoryMB:                h.MemoryMB,
		Model:                   h.Model,
		StorageVmotionSupported: h.StorageVmotionSupported,
		Vendor:                  h.Vendor,
		VmotionSupported:        h.VmotionSupported,
	}
	if h.StorageAdapters != nil {
		adapters := make([]api.HostStorageAdapter, 0, len(*h.StorageAdapters))
		for _, adapter := range *h.StorageAdapters {
			adapters = append(adapters, api.HostStorageAdapter(adapter))
		}
		result.StorageAdapters = &adapters
	}
	if h.StorageLuns != nil {
		luns := make([]api.HostStorageLun, 0, len(*h.StorageLuns))
		for _, lun := range *h.StorageLuns {
			luns = append(luns, api.HostStorageLun{
				AdapterDevices: lun.AdapterDevices, CanonicalName: lun.CanonicalName,
				Key: lun.Key, LunUuid: lun.LunUuid, Model: lun.Model, Vendor: lun.Vendor,
				Multipath: hostMultipathToAPI(lun.Multipath),
			})
		}
		result.StorageLuns = &luns
	}
	if h.NvmeTopology != nil {
		result.NvmeTopology = hostNvmeTopologyToAPI(*h.NvmeTopology)
	}
	return result
}

func hostMultipathToAPI(m *svcmodel.HostStorageMultipath) *api.HostStorageMultipath {
	if m == nil {
		return nil
	}

	result := &api.HostStorageMultipath{
		LogicalUnitId: m.LogicalUnitId, LogicalUnitKey: m.LogicalUnitKey, PathSource: m.PathSource,
		Policy: m.Policy, PreferredPath: m.PreferredPath,
		ReportedPathCount:      m.ReportedPathCount,
		StorageArrayTypePolicy: m.StorageArrayTypePolicy,
	}
	if m.Paths != nil {
		paths := make([]api.HostStoragePath, 0, len(*m.Paths))
		for _, path := range *m.Paths {
			paths = append(paths, api.HostStoragePath{
				AdapterDevice: path.AdapterDevice, AdapterKey: path.AdapterKey, IsWorkingPath: path.IsWorkingPath,
				Key: path.Key, LegacyState: path.LegacyState, LunRef: path.LunRef, Name: path.Name,
				Slot: path.Slot, State: path.State, SystemState: path.SystemState,
				TargetTransport: (*api.HostStorageTarget)(path.TargetTransport),
			})
		}
		count := len(paths)
		result.Paths = &paths
		result.ReportedPathCount = &count
	}
	return result
}

func hostNvmeTopologyToAPI(interfaces []svcmodel.HostNvmeInterface) *[]api.HostNvmeInterface {
	result := make([]api.HostNvmeInterface, 0, len(interfaces))
	for _, iface := range interfaces {
		mapped := api.HostNvmeInterface{AdapterKey: iface.AdapterKey, Key: iface.Key}
		if iface.ConnectedControllers != nil {
			controllers := make([]api.HostNvmeController, 0, len(*iface.ConnectedControllers))
			for _, controller := range *iface.ConnectedControllers {
				c := api.HostNvmeController{
					AdapterKey: controller.AdapterKey, ControllerNumber: controller.ControllerNumber,
					FirmwareVersion: controller.FirmwareVersion, Key: controller.Key,
					Model: controller.Model, Name: controller.Name,
					TransportType: controller.TransportType, VendorId: controller.VendorId,
				}
				if controller.Namespaces != nil {
					namespaces := make([]api.HostNvmeNamespace, 0, len(*controller.Namespaces))
					for _, namespace := range *controller.Namespaces {
						namespaces = append(namespaces, api.HostNvmeNamespace(namespace))
					}
					c.Namespaces = &namespaces
				}
				controllers = append(controllers, c)
			}
			mapped.ConnectedControllers = &controllers
		}
		result = append(result, mapped)
	}
	return &result
}

func networkToAPI(n svcmodel.Network) api.Network {
	network := api.Network{
		Name:     n.Name,
		Type:     api.NetworkType(n.Type),
		VlanId:   n.VlanId,
		VmsCount: n.VmsCount,
	}
	if n.Switch != nil {
		network.Switch = &api.InventoryNetworkSwitch{
			Name: n.Switch.Name,
			Type: api.InventoryNetworkSwitchType(n.Switch.Type),
			Mtu:  n.Switch.MTU,
		}
	}
	return network
}

func vmResourceBreakdownToAPI(b svcmodel.VMResourceBreakdown) api.VMResourceBreakdown {
	result := api.VMResourceBreakdown{
		Total:                          b.Total,
		TotalForMigratable:             b.TotalForMigratable,
		TotalForMigratableWithWarnings: b.TotalForMigratableWithWarnings,
		TotalForNotMigratable:          b.TotalForNotMigratable,
	}
	if b.Histogram != nil {
		histogram := histogramToAPI(*b.Histogram)
		result.Histogram = &histogram
	}
	return result
}

func histogramToAPI(h svcmodel.Histogram) api.Histogram {
	return api.Histogram{
		Data:     h.Data,
		MinValue: h.MinValue,
		Step:     h.Step,
	}
}

func diskSizeTierSummaryToAPI(s svcmodel.DiskSizeTierSummary) api.DiskSizeTierSummary {
	return api.DiskSizeTierSummary{TotalSizeTB: s.TotalSizeTB, VmCount: s.VmCount}
}

func diskTypeSummaryToAPI(s svcmodel.DiskTypeSummary) api.DiskTypeSummary {
	return api.DiskTypeSummary{TotalSizeTB: s.TotalSizeTB, VmCount: s.VmCount}
}

func issuesBreakdownToAPI(i svcmodel.IssuesBreakdown) api.IssuesBreakdown {
	return api.IssuesBreakdown{
		Advisory:    i.Advisory,
		Critical:    i.Critical,
		Error:       i.Error,
		Information: i.Information,
		Warning:     i.Warning,
	}
}

func migrationIssueToAPI(m svcmodel.MigrationIssue) api.MigrationIssue {
	return api.MigrationIssue{
		Assessment: m.Assessment,
		Count:      m.Count,
		Id:         m.Id,
		Label:      m.Label,
	}
}

func osInfoToAPI(o svcmodel.OsInfo) api.OsInfo {
	result := api.OsInfo{
		Count:                 o.Count,
		Supported:             o.Supported,
		UpgradeRecommendation: o.UpgradeRecommendation,
	}
	if o.MtvStatus != nil {
		status := api.OsInfoMtvStatus(*o.MtvStatus)
		result.MtvStatus = &status
	}
	if o.SupportTier != nil {
		tier := api.OsInfoSupportTier(*o.SupportTier)
		result.SupportTier = &tier
	}
	return result
}
