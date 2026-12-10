package models

import "github.com/kubev2v/migration-planner/pkg/inventory"

// Datastore represents a VMware datastore.
type Datastore struct {
	StorageArrays           StorageArrays    `db:"storageArrays" json:"storageArrays,omitempty"`
	StorageContainerID      string           `db:"storageContainerId" json:"storageContainerId,omitempty"`
	Cluster                 string           `db:"cluster" json:"-"`
	BackingDeviceIDs        BackingDeviceIDs `db:"backingDeviceIds" json:"-"`
	DiskId                  string           `db:"diskId" json:"diskId"`
	FilesystemType          string           `db:"filesystemType" json:"filesystemType,omitempty"`
	FilesystemMajorVersion  int32            `db:"filesystemMajorVersion" json:"filesystemMajorVersion,omitempty"`
	FreeCapacityGB          float64          `db:"freeCapacityGB" json:"freeCapacityGB"`
	HardwareAcceleratedMove bool             `db:"hardwareAcceleratedMove" json:"hardwareAcceleratedMove"`
	HostId                  string           `db:"hostId" json:"hostId"`
	Model                   string           `db:"model" json:"model"`
	ProtocolType            string           `db:"protocolType" json:"protocolType"`
	TotalCapacityGB         float64          `db:"totalCapacityGB" json:"totalCapacityGB"`
	Type                    string           `db:"type" json:"type"`
	Vendor                  string           `db:"vendor" json:"vendor"`
	SiocEnabled             bool             `db:"siocEnabled" json:"siocEnabled"`
	SiocThreshold           int              `db:"siocCongestionThreshold" json:"siocCongestionThreshold"`
	SiocMode                string           `db:"siocCongestionThresholdMode" json:"siocCongestionThresholdMode"`
	SiocPercent             int              `db:"siocPercentOfPeakThroughput" json:"siocPercentOfPeakThroughput"`
}

// Os represents an operating system summary.
type Os struct {
	Name                  string  `db:"name" json:"name"`
	Count                 int     `db:"count" json:"count"`
	Supported             bool    `db:"supported" json:"supported"`
	UpgradeRecommendation *string `db:"upgrade_recommendation" json:"upgradeRecommendation,omitempty"`
}

// Host represents a VMware ESXi host.
type Host struct {
	Datacenter              string                         `db:"datacenter" json:"datacenter,omitempty"`
	Cluster                 string                         `db:"cluster" json:"-"`
	CpuModel                string                         `db:"cpuModel" json:"cpuModel,omitempty"`
	SerialNumber            string                         `db:"serialNumber" json:"serialNumber,omitempty"`
	CpuCores                int                            `db:"cpuCores" json:"cpuCores"`
	CpuSockets              int                            `db:"cpuSockets" json:"cpuSockets"`
	Id                      string                         `db:"id" json:"id"`
	MemoryMB                int                            `db:"memoryMB" json:"memoryMB"`
	Model                   string                         `db:"model" json:"model"`
	Vendor                  string                         `db:"vendor" json:"vendor"`
	VMotionSupported        *bool                          `db:"vmotionSupported" json:"vmotionSupported"`
	StorageVMotionSupported *bool                          `db:"storageVmotionSupported" json:"storageVmotionSupported"`
	StorageAdapters         []inventory.HostStorageAdapter `db:"-" json:"storageAdapters,omitempty"`
	StorageLuns             []inventory.HostStorageLun     `db:"-" json:"storageLuns,omitempty"`
	NvmeTopology            []inventory.HostNvmeInterface  `db:"-" json:"nvmeTopology,omitempty"`
	StorageSource           string                         `db:"storageSource" json:"-"`
}

// Network represents a VMware network.
type Network struct {
	Cluster    string  `db:"cluster" json:"-"`
	Name       string  `db:"name" json:"name"`
	Type       string  `db:"type" json:"type"`
	VlanId     string  `db:"vlanId" json:"vlanId"`
	VmsCount   int     `db:"vmsCount" json:"vmsCount"`
	SwitchName *string `db:"switch_name" json:"-"`
	SwitchMTU  *int32  `db:"switch_mtu" json:"-"`
}

// Cluster represents a VMware cluster with its resources.
type Cluster struct {
	Name            string           `json:"name"`
	ClusterFeatures *ClusterFeatures `json:"clusterFeatures,omitempty"`
	Datastores      []Datastore      `json:"datastores"`
	Hosts           []Host           `json:"hosts"`
	Networks        []Network        `json:"networks"`
}

// ClusterFeatures represents VMware cluster feature settings (DRS, etc).
type ClusterFeatures struct {
	DrsEnabled *bool   `json:"drsEnabled,omitempty"`
	DrsMode    *string `json:"drsMode,omitempty"`
	HaEnabled  *bool   `json:"haEnabled,omitempty"`
}
