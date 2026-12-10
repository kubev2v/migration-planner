package inventory

import "time"

// Inventory is the domain representation of infrastructure inventory.
// It contains vCenter-level data and per-cluster inventories.
type Inventory struct {
	VCenterID      string
	VCenter        *InventoryData
	Clusters       map[string]InventoryData
	VCenterVersion string
	CreatedAt      *time.Time
	CollectionTime *time.Time
}

// InventoryData contains VM and infrastructure data for a scope (vCenter or cluster).
type InventoryData struct {
	VMs                VMsData
	Infra              InfraData
	ClusterFeatures    *ClusterFeatures
	ClusterUtilization *ClusterUtilization
}

// ClusterUtilization contains rightsizing utilization metrics for a cluster.
// Nested in InventoryData; ClusterID/ClusterName omitted as redundant (cluster ID is the map key).
// Contains only utilization percentages (0-100) needed for rightsizing-based sizing calculations.
type ClusterUtilization struct {
	CpuAvg     float64
	CpuP95     float64
	CpuMax     float64
	MemAvg     float64
	MemP95     float64
	MemMax     float64
	Confidence float64
}

// ClusterFeatures contains cluster-level feature information.
type ClusterFeatures struct {
	DrsEnabled *bool   `json:"drsEnabled,omitempty"`
	DrsMode    *string `json:"drsMode,omitempty"`
	HaEnabled  *bool   `json:"haEnabled,omitempty"`
}

// VMsData contains aggregated VM statistics and distribution data.
type VMsData struct {
	Total                       int
	TotalMigratable             int
	TotalMigratableWithWarnings int
	TotalWithSharedDisks        int
	TotalWithRDM                int
	TotalWithFaultTolerance     int
	PowerStates                 map[string]int
	OSInfo                      map[string]OSInfo
	CPUCores                    ResourceBreakdown
	RamGB                       ResourceBreakdown
	DiskCount                   ResourceBreakdown
	DiskGB                      ResourceBreakdown
	NicCount                    ResourceBreakdown
	DistributionByCPUTier       map[string]int
	DistributionByMemoryTier    map[string]int
	DistributionByNICCount      map[string]int
	DistributionByComplexity    map[string]int
	ComplexityDistribution      map[string]DiskSizeTierSummary
	DiskSizeTiers               map[string]DiskSizeTierSummary
	DiskComplexityTiers         map[string]DiskSizeTierSummary // 4-bucket complexity tiers for estimation engine
	DiskTypes                   map[string]DiskTypeSummary
	MigrationWarnings           []MigrationIssue
	NotMigratableReasons        []MigrationIssue
	IssuesBreakdown             IssuesBreakdown
}

// IssuesBreakdown holds the number of VMs affected per issue severity category.
// A VM with multiple issues of the same category is counted once per category.
type IssuesBreakdown struct {
	Critical    int
	Warning     int
	Information int
	Advisory    int
	Error       int
}

// InfraData contains infrastructure-level data (hosts, datastores, networks).
type InfraData struct {
	Hosts                   []Host
	HostPowerStates         map[string]int
	Datastores              []Datastore
	Networks                []Network
	TotalHosts              int
	TotalDatacenters        int
	ClustersPerDatacenter   []int
	StandaloneHostsDetected bool
	CPUOverCommitment       *float64
	MemoryOverCommitment    *float64
}

// ResourceBreakdown contains resource totals split by migrability status.
type ResourceBreakdown struct {
	Total                          int
	TotalForMigratable             int
	TotalForMigratableWithWarnings int
	TotalForNotMigratable          int
}

// OSInfo contains OS distribution information.
type OSInfo struct {
	Count                 int
	IsSupported           bool
	SupportTier           string
	MTVStatus             string
	UpgradeRecommendation string
}

// MigrationIssue represents a migration concern with its count.
type MigrationIssue struct {
	ID         string
	Label      string
	Category   string
	Assessment string
	Count      int
}

// DiskSizeTierSummary contains VM count and total size for a disk size tier.
type DiskSizeTierSummary struct {
	VMCount     int
	TotalSizeTB float64
}

// DiskTypeSummary contains disk usage aggregated by datastore type.
type DiskTypeSummary struct {
	Type        string
	VMCount     int
	TotalSizeTB float64
}

// Host represents a VMware ESXi host.
type Host struct {
	ID                      string
	SourceID                string
	Datacenter              string
	Cluster                 string
	CpuModel                string
	SerialNumber            string
	Vendor                  string
	Model                   string
	CpuCores                int
	CpuSockets              int
	MemoryMB                int
	VMotionSupported        *bool
	StorageVMotionSupported *bool
	StorageAdapters         []HostStorageAdapter
	StorageLuns             []HostStorageLun
	NvmeTopology            []HostNvmeInterface
}

// HostStorageAdapter contains the available source facts for one host adapter.
type HostStorageAdapter struct {
	Device   string `json:"device,omitempty"`
	Key      string `json:"key,omitempty"`
	Type     string `json:"type,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Model    string `json:"model,omitempty"`
	Driver   string `json:"driver,omitempty"`
	NodeWWN  string `json:"nodeWwn,omitempty"`
	PortWWN  string `json:"portWwn,omitempty"`
}

// HostStorageLun is a host-visible LUN with optional multipath facts.
type HostStorageLun struct {
	CanonicalName  string                `json:"canonicalName,omitempty"`
	Key            string                `json:"key,omitempty"`
	LunUUID        string                `json:"lunUuid,omitempty"`
	Vendor         string                `json:"vendor,omitempty"`
	Model          string                `json:"model,omitempty"`
	AdapterDevices []string              `json:"adapterDevices,omitempty"`
	Multipath      *HostStorageMultipath `json:"multipath,omitempty"`
}

// HostStorageMultipath describes the source logical unit and its reported
// paths. A nil list means the source did not report a usable path count.
type HostStorageMultipath struct {
	LogicalUnitKey         string            `json:"logicalUnitKey,omitempty"`
	LogicalUnitID          string            `json:"logicalUnitId,omitempty"`
	Policy                 string            `json:"policy,omitempty"`
	PreferredPath          string            `json:"preferredPath,omitempty"`
	StorageArrayTypePolicy string            `json:"storageArrayTypePolicy,omitempty"`
	PathSource             string            `json:"pathSource,omitempty"`
	Paths                  []HostStoragePath `json:"paths"`
}

// HostStoragePath retains one reported logical-unit path or RVTools path slot.
type HostStoragePath struct {
	Key             string             `json:"key,omitempty"`
	Name            string             `json:"name,omitempty"`
	LUNRef          string             `json:"lunRef,omitempty"`
	AdapterKey      string             `json:"adapterKey,omitempty"`
	AdapterDevice   string             `json:"adapterDevice,omitempty"`
	State           string             `json:"state,omitempty"`
	SystemState     string             `json:"systemState,omitempty"`
	LegacyState     string             `json:"legacyState,omitempty"`
	Slot            int                `json:"slot,omitempty"`
	IsWorkingPath   *bool              `json:"isWorkingPath,omitempty"`
	TargetTransport *HostStorageTarget `json:"targetTransport,omitempty"`
}

// HostStorageTarget describes the remote transport reported for a path.
type HostStorageTarget struct {
	Type       string   `json:"type,omitempty"`
	Protocol   string   `json:"protocol,omitempty"`
	NodeWWN    string   `json:"nodeWorldWideName,omitempty"`
	PortWWN    string   `json:"portWorldWideName,omitempty"`
	ISCSIName  string   `json:"iscsiName,omitempty"`
	ISCSIAlias string   `json:"iscsiAlias,omitempty"`
	Addresses  []string `json:"addresses,omitempty"`
	VnportMAC  string   `json:"vnportMac,omitempty"`
	FcfMAC     string   `json:"fcfMac,omitempty"`
	VLANID     *int32   `json:"vlanId,omitempty"`
}

// HostNvmeInterface owns its connected controllers within the host.
type HostNvmeInterface struct {
	Key                  string               `json:"key"`
	AdapterKey           string               `json:"adapterKey,omitempty"`
	ConnectedControllers []HostNvmeController `json:"connectedControllers,omitempty"`
}

// HostNvmeController retains source topology and transport values.
type HostNvmeController struct {
	Key              string              `json:"key,omitempty"`
	ControllerNumber int32               `json:"controllerNumber"`
	Name             string              `json:"name,omitempty"`
	SubNQN           string              `json:"subnqn,omitempty"`
	AdapterKey       string              `json:"associatedAdapter,omitempty"`
	TransportType    string              `json:"transportType,omitempty"`
	VendorID         string              `json:"vendorId,omitempty"`
	Model            string              `json:"model,omitempty"`
	SerialNumber     string              `json:"serialNumber,omitempty"`
	FirmwareVersion  string              `json:"firmwareVersion,omitempty"`
	Namespaces       []HostNvmeNamespace `json:"attachedNamespace,omitempty"`
}

// HostNvmeNamespace is scoped to its controller; the ID is not globally unique.
type HostNvmeNamespace struct {
	Key              string `json:"key,omitempty"`
	Name             string `json:"name,omitempty"`
	ID               int32  `json:"id"`
	BlockSize        int32  `json:"blockSize"`
	CapacityInBlocks int64  `json:"capacityInBlocks"`
}

// StorageIoConfiguration represents VMware Storage I/O Control settings for a datastore.
type StorageIoConfiguration struct {
	Enabled                 bool
	CongestionThreshold     int
	CongestionThresholdMode string
	PercentOfPeakThroughput int
}

// StorageArray contains authoritative source VASA identity, separate from LUN inquiry data.
type StorageArray struct {
	UUID     string `json:"uuid,omitempty"`
	Name     string `json:"name,omitempty"`
	VendorID string `json:"vendorId,omitempty"`
	ModelID  string `json:"modelId,omitempty"`
}

// Datastore represents a VMware datastore.
type Datastore struct {
	StorageArrays          []StorageArray
	StorageContainerID     string
	DiskId                 string
	BackingDeviceIDs       []string
	FilesystemType         string
	FilesystemMajorVersion int32
	FreeCapacityGB         float64
	TotalCapacityGB        float64
	Type                   string
	StorageProtocol        string
	VsanSnapshotSupport    bool
	HostId                 string
	Model                  string
	ProtocolType           string
	Vendor                 string
	StorageIoConfiguration *StorageIoConfiguration
}

// Network represents a VMware network.
type Network struct {
	Name     string
	Type     string
	VlanId   string
	VmsCount int
	Switch   *NetworkSwitch `json:",omitempty"`
}

type NetworkSwitch struct {
	Name string `json:"name"`
	Type string `json:"type"`
	MTU  *int32 `json:"mtu"`
}
