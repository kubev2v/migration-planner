
CREATE TABLE IF NOT EXISTS vinfo (
    "VM ID" VARCHAR PRIMARY KEY,
    "VM" VARCHAR,
    "Annotation" VARCHAR,
    "Folder ID" VARCHAR,
    "Folder" VARCHAR,
    "Host" VARCHAR,
    "Host ID" VARCHAR,
    "SMBIOS UUID" VARCHAR,
    "VM UUID" VARCHAR,
    "Firmware" VARCHAR,
    "Powerstate" VARCHAR,
    "Connection state" VARCHAR,
    "FT State" VARCHAR,
    "CPUs" INTEGER DEFAULT 0,
    "Memory" INTEGER DEFAULT 0,
    "OS according to the configuration file" VARCHAR,
    "OS according to the VMware Tools" VARCHAR,
    "DNS Name" VARCHAR,
    "Primary IP Address" VARCHAR,
    "In Use MiB" INTEGER DEFAULT 0,
    "Template" BOOLEAN DEFAULT false,
    "CBT" BOOLEAN DEFAULT false,
    "EnableUUID" BOOLEAN DEFAULT false,
    "Datacenter" VARCHAR,
    "Cluster" VARCHAR,
    "HW version" VARCHAR,
    "Total disk capacity MiB" INTEGER DEFAULT 0,
    "Provisioned MiB" INTEGER DEFAULT 0,
    "Resource pool" VARCHAR,
    "VI SDK UUID" VARCHAR,
    "Network #1" VARCHAR,
    "Network #2" VARCHAR,
    "Network #3" VARCHAR,
    "Network #4" VARCHAR,
    "Network #5" VARCHAR,
    "Network #6" VARCHAR,
    "Network #7" VARCHAR,
    "Network #8" VARCHAR,
    "OsDiskComplexity" INTEGER DEFAULT 0,
    "migration_excluded" BOOLEAN DEFAULT false,
    "labels" VARCHAR DEFAULT '[]',
    "guest_apps" VARCHAR DEFAULT '[]'
);

CREATE TABLE IF NOT EXISTS vm_metadata (
    vm_id VARCHAR NOT NULL,
    key VARCHAR NOT NULL,
    value VARCHAR NOT NULL,
    PRIMARY KEY (vm_id, key, value),
    FOREIGN KEY (vm_id) REFERENCES vinfo("VM ID")
);

CREATE TABLE IF NOT EXISTS vcpu (
    "VM ID" VARCHAR,
    "Hot Add" BOOLEAN DEFAULT false,
    "Hot Remove" BOOLEAN DEFAULT false,
    "Sockets" INTEGER DEFAULT 0,
    "Cores p/s" INTEGER DEFAULT 0,
    FOREIGN KEY ("VM ID") REFERENCES vinfo("VM ID")
);

CREATE TABLE IF NOT EXISTS vmemory (
    "VM ID" VARCHAR,
    "Hot Add" BOOLEAN DEFAULT false,
    "Ballooned" INTEGER DEFAULT 0,
    FOREIGN KEY ("VM ID") REFERENCES vinfo("VM ID")
);

CREATE TABLE IF NOT EXISTS vdisk (
    "VM ID" VARCHAR,
    "Disk Key" VARCHAR,
    "Unit #" VARCHAR,
    "Path" VARCHAR,
    "Disk Path" VARCHAR,
    "Capacity MiB" BIGINT DEFAULT 0,
    "Sharing mode" BOOLEAN DEFAULT false,
    "Raw" BOOLEAN DEFAULT false,
    "Shared Bus" VARCHAR,
    "Disk Mode" VARCHAR,
    "Disk UUID" VARCHAR,
    "Thin" BOOLEAN DEFAULT false,
    "Controller" VARCHAR,
    "Label" VARCHAR,
    "SCSI Unit #" VARCHAR,
    FOREIGN KEY ("VM ID") REFERENCES vinfo("VM ID")
);

CREATE TABLE IF NOT EXISTS vnetwork (
    "VM ID" VARCHAR,
    "Network" VARCHAR,
    "Mac Address" VARCHAR,
    "NIC label" VARCHAR,
    "Adapter" VARCHAR,
    "Switch" VARCHAR,
    "Connected" BOOLEAN DEFAULT false,
    "Starts Connected" BOOLEAN DEFAULT false,
    "Type" VARCHAR,
    "IPv4 Addresses" VARCHAR[] DEFAULT [],
    "IPv6 Addresses" VARCHAR[] DEFAULT [],
    "VLAN" VARCHAR,
    "Cluster" VARCHAR,
    "Port Group ID" VARCHAR,
    "Port Group Type" VARCHAR,
    FOREIGN KEY ("VM ID") REFERENCES vinfo("VM ID")
);

CREATE TABLE IF NOT EXISTS vhost (
    "Datacenter" VARCHAR,
    "Cluster" VARCHAR,
    "# Cores" INTEGER DEFAULT 0,
    "# CPU" INTEGER DEFAULT 0,
    "Object ID" VARCHAR,
    "# Memory" INTEGER DEFAULT 0,
    "CPU Model" VARCHAR,
    "Serial Number" VARCHAR,
    "Model" VARCHAR,
    "Vendor" VARCHAR,
    "Host" VARCHAR,
    "Config status" VARCHAR DEFAULT 'green',
    "VMotion support" BOOLEAN DEFAULT false,
    "Storage VMotion support" BOOLEAN DEFAULT false
);

CREATE TABLE IF NOT EXISTS vdatastore (
    "Hosts" VARCHAR,
    "Address" VARCHAR,
    "Name" VARCHAR,
    "Object ID" VARCHAR,
    "Free MiB" DOUBLE DEFAULT 0.0,
    "MHA" BOOLEAN DEFAULT false,
    "Capacity MiB" DOUBLE DEFAULT 0.0,
    "Type" VARCHAR,
    "Backing Devices" VARCHAR DEFAULT '[]',
    "SIOC Enabled" BOOLEAN DEFAULT false,
    "SIOC Congestion Threshold" INTEGER DEFAULT 30,
    "SIOC Congestion Threshold Mode" VARCHAR DEFAULT 'automatic',
    "SIOC Percent Of Peak Throughput" INTEGER DEFAULT 90
);

CREATE TABLE IF NOT EXISTS vhba (
    "Device" VARCHAR,
    "Type" VARCHAR
);

CREATE TABLE IF NOT EXISTS dvport (
    "Port" VARCHAR,
    "VLAN" VARCHAR,
    "Switch" VARCHAR,
    "Object ID" VARCHAR,
    "Key" VARCHAR,
    "Switch ID" VARCHAR
);

CREATE TABLE IF NOT EXISTS vport (
    "Host" VARCHAR,
    "Port Group" VARCHAR,
    "Switch" VARCHAR,
    "VLAN" VARCHAR,
    "Key" VARCHAR
);

CREATE TABLE IF NOT EXISTS dvswitch (
    "Name" VARCHAR,
    "Switch" VARCHAR,
    "Object ID" VARCHAR,
    "Max MTU" INTEGER
);

CREATE TABLE IF NOT EXISTS vswitch (
    "Host" VARCHAR,
    "Switch" VARCHAR,
    "Key" VARCHAR,
    "MTU" INTEGER
);

CREATE TABLE IF NOT EXISTS vsc_vmk (
    "Host" VARCHAR,
    "Host ID" VARCHAR,
    "Device" VARCHAR,
    "Key" VARCHAR,
    "Port Group" VARCHAR,
    "Type" VARCHAR,
    "MTU" INTEGER
);

CREATE TABLE IF NOT EXISTS physical_nic_connections (
    "Host ID" VARCHAR,
    "NIC" VARCHAR,
    "Switch" VARCHAR,
    "Switch ID" VARCHAR,
    "Switch Type" VARCHAR,
    "Uplink" VARCHAR,
    "Uplink Port Key" VARCHAR,
    "Uplink Port Group Key" VARCHAR
);

CREATE TABLE IF NOT EXISTS host_network_policies (
    "Host ID" VARCHAR,
    "Switch" VARCHAR,
    "Switch ID" VARCHAR,
    "Switch Type" VARCHAR,
    "Port Group" VARCHAR,
    "Port Group ID" VARCHAR,
    "Teaming" JSON,
    "LACP" JSON
);

CREATE TABLE IF NOT EXISTS concerns (
    "VM_ID" VARCHAR,
    "Concern_ID" VARCHAR,
    "Label" VARCHAR,
    "Category" VARCHAR,
    "Assessment" VARCHAR,
    FOREIGN KEY ("VM_ID") REFERENCES vinfo("VM ID")
);

CREATE TABLE IF NOT EXISTS vcluster (
    "Name" VARCHAR,
    "Object ID" VARCHAR,
    "DrsEnabled" BOOLEAN DEFAULT false,
    "DrsDefaultVmBehavior" VARCHAR DEFAULT 'None',
    "DasEnabled" BOOLEAN DEFAULT false
);

CREATE TABLE IF NOT EXISTS about (
    "APIVersion" VARCHAR,
    "Product" VARCHAR,
    "InstanceUuid" VARCHAR,
);

