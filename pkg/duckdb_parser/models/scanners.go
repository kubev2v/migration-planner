package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"

	"go.uber.org/zap"

	"github.com/kubev2v/migration-planner/pkg/inventory"
)

// Disks is a slice of Disk that implements sql.Scanner for DuckDB LIST type.
type Disks []Disk

func (d *Disks) Scan(value interface{}) error {
	if value == nil {
		*d = nil
		return nil
	}
	slice, ok := value.([]interface{})
	if !ok {
		return fmt.Errorf("Disks.Scan: expected []interface{}, got %T", value)
	}
	result := make([]Disk, 0, len(slice))
	tracker := NewControllerTracker()

	for _, item := range slice {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		controller := toString(m["Controller"])
		controllerKey, bus := tracker.GetKeyAndBus(controller)
		var backingDeviceIDs BackingDeviceIDs
		if err := backingDeviceIDs.Scan(m["DatastoreBackingDeviceIDs"]); err != nil {
			return err
		}

		disk := Disk{
			Key:                             toString(m["Key"]),
			UnitNumber:                      toInt32(m["UnitNumber"]),
			ControllerKey:                   controllerKey,
			File:                            toString(m["File"]),
			Capacity:                        toInt64(m["Capacity"]),
			Shared:                          toBool(m["Shared"]),
			RDM:                             toBool(m["RDM"]),
			Bus:                             bus,
			Mode:                            toString(m["Mode"]),
			Serial:                          toString(m["Serial"]),
			Thin:                            toString(m["Thin"]),
			Controller:                      controller,
			Label:                           toString(m["Label"]),
			SCSIUnit:                        toString(m["SCSIUnit"]),
			Datastore:                       Ref{ID: toString(m["Datastore"])},
			DatastoreName:                   toString(m["DatastoreName"]),
			DatastoreType:                   toString(m["DatastoreType"]),
			DatastoreFilesystemType:         toString(m["DatastoreFilesystemType"]),
			DatastoreFilesystemMajorVersion: toInt32(m["DatastoreFilesystemMajorVersion"]),
			DatastoreStorageProtocol:        toString(m["DatastoreStorageProtocol"]),
			DatastoreBackingDeviceIDs:       backingDeviceIDs,
			DatastoreVendor:                 toString(m["DatastoreVendor"]),
			DatastoreModel:                  toString(m["DatastoreModel"]),
		}
		if lunUUID := strings.TrimSpace(toString(m["RDMLunUUID"])); disk.RDM && lunUUID != "" {
			disk.RDMBacking = &RDMBacking{LunUUID: lunUUID}
		}
		if thin, ok := m["ThinProvisioned"].(bool); ok {
			disk.ThinProvisioned = &thin
		}
		if eager, ok := m["EagerlyScrubbed"].(bool); ok {
			disk.EagerlyScrubbed = &eager
		}
		if disk.RDM {
			disk.RDMBacking = scanRDMBacking(m, disk.RDMBacking)
		}
		result = append(result, disk)
	}
	*d = result
	return nil
}

// scanRDMBacking rebuilds the backing object with every collected detail.
// An existing object carries a LUN UUID collected before the OMA-2505
// columns; preserve it. The backing is exposed when at least one meaningful
// value exists: an identifier, a physical/virtual mode, or a matched host
// LUN. Unknown mode alone never creates an otherwise empty object.
func scanRDMBacking(m map[string]interface{}, existing *RDMBacking) *RDMBacking {
	backing := RDMBacking{}
	if existing != nil {
		backing.LunUUID = existing.LunUUID
	}
	backing.DeviceName = strings.TrimSpace(toString(m["RDMDeviceName"]))
	backing.BackingUUID = strings.TrimSpace(toString(m["RDMBackingUUID"]))

	mode := strings.ToLower(strings.TrimSpace(toString(m["RDMCompatibilityMode"])))
	switch mode {
	case "physical", "virtual", "unknown":
		backing.CompatibilityMode = mode
	default:
		backing.CompatibilityMode = "unknown"
	}

	if hostID := strings.TrimSpace(toString(m["RDMHostID"])); hostID != "" {
		backing.HostLun = &RDMHostLun{
			HostID:        hostID,
			Key:           strings.TrimSpace(toString(m["RDMHostLunKey"])),
			CanonicalName: strings.TrimSpace(toString(m["RDMHostLunCanonicalName"])),
			LunUUID:       strings.TrimSpace(toString(m["RDMHostLunUUID"])),
		}
	}

	meaningful := backing.LunUUID != "" ||
		backing.DeviceName != "" ||
		backing.BackingUUID != "" ||
		backing.CompatibilityMode == "physical" ||
		backing.CompatibilityMode == "virtual" ||
		backing.HostLun != nil
	if !meaningful {
		return nil
	}
	return &backing
}

func (d Disks) Value() (driver.Value, error) {
	return d, nil
}

// BackingDeviceIDs scans backing device identifiers from DuckDB values.
type BackingDeviceIDs []string

func (ids *BackingDeviceIDs) Scan(value interface{}) error {
	*ids = nil
	switch value := value.(type) {
	case []string:
		*ids = append(BackingDeviceIDs(nil), value...)
	case []interface{}:
		result := make(BackingDeviceIDs, 0, len(value))
		for _, item := range value {
			if item != nil {
				result = append(result, toString(item))
			}
		}
		*ids = result
	case string:
		var result []string
		if err := json.Unmarshal([]byte(value), &result); err != nil {
			zap.S().Named("duckdb_parser").Warnw("failed to parse datastore backing devices", "error", err)
			return nil
		}
		*ids = result
	}
	return nil
}

// StorageArrays scans source VASA records stored as JSON text.
type StorageArrays []inventory.StorageArray

func (arrays *StorageArrays) Scan(value any) error {
	*arrays = nil
	if value == nil {
		return nil
	}

	var data []byte
	switch value := value.(type) {
	case string:
		data = []byte(value)
	case []byte:
		data = value
	default:
		return fmt.Errorf("StorageArrays.Scan: unexpected type %T", value)
	}
	if len(data) == 0 {
		return nil
	}

	var records []inventory.StorageArray
	if err := json.Unmarshal(data, &records); err != nil {
		zap.S().Named("duckdb_parser").Warn("invalid datastore storage-array JSON")
		return nil
	}
	*arrays = records
	return nil
}

// NICs is a slice of NIC that implements sql.Scanner for DuckDB LIST type.
type NICs []NIC

func (n *NICs) Scan(value interface{}) error {
	if value == nil {
		*n = nil
		return nil
	}
	slice, ok := value.([]interface{})
	if !ok {
		return fmt.Errorf("NICs.Scan: expected []interface{}, got %T", value)
	}
	result := make([]NIC, 0, len(slice))
	for _, item := range slice {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		var ipv4, ipv6 Networks
		if err := ipv4.Scan(m["IPv4Addresses"]); err != nil {
			return fmt.Errorf("NICs.Scan: IPv4Addresses: %w", err)
		}
		if err := ipv6.Scan(m["IPv6Addresses"]); err != nil {
			return fmt.Errorf("NICs.Scan: IPv6Addresses: %w", err)
		}
		nic := NIC{
			Network:       Ref{ID: toString(m["Network"])},
			MAC:           toString(m["MAC"]),
			Label:         toString(m["Label"]),
			Adapter:       toString(m["Adapter"]),
			Switch:        toString(m["Switch"]),
			Type:          toString(m["Type"]),
			VlanID:        toString(m["VlanID"]),
			IPv4Addresses: append([]string{}, ipv4...),
			IPv6Addresses: append([]string{}, ipv6...),
		}

		connected, hasConnected := m["Connected"].(bool)
		if hasConnected {
			nic.Connected = &connected
		}

		startsConnected, hasStartsConnected := m["StartsConnected"].(bool)
		if hasStartsConnected {
			nic.StartsConnected = &startsConnected
		}

		group := toString(m["PortGroup"])
		if group != "" {
			err := json.Unmarshal([]byte(group), &nic.PortGroup)
			if err != nil {
				zap.S().Named("duckdb_parser").Warnw("failed to parse NIC port group", "error", err)
				nic.PortGroup = nil
			}
		}

		result = append(result, nic)
	}
	*n = result
	return nil
}

func (n NICs) Value() (driver.Value, error) {
	return n, nil
}

// Networks is a slice of strings that implements sql.Scanner for DuckDB LIST type.
type Networks []string

func (n *Networks) Scan(value interface{}) error {
	if value == nil {
		*n = nil
		return nil
	}
	slice, ok := value.([]interface{})
	if !ok {
		return fmt.Errorf("Networks.Scan: expected []interface{}, got %T", value)
	}
	result := make([]string, 0, len(slice))
	for _, item := range slice {
		if s := toString(item); s != "" {
			result = append(result, s)
		}
	}
	*n = result
	return nil
}

func (n Networks) Value() (driver.Value, error) {
	return n, nil
}

// Labels is a slice of strings that implements sql.Scanner for DuckDB LIST type.
type Labels []string

func (l *Labels) Scan(value interface{}) error {
	if value == nil {
		*l = nil
		return nil
	}
	slice, ok := value.([]interface{})
	if !ok {
		return fmt.Errorf("Labels.Scan: expected []interface{}, got %T", value)
	}
	result := make([]string, 0, len(slice))
	for _, item := range slice {
		if s := toString(item); s != "" {
			result = append(result, s)
		}
	}
	*l = result
	return nil
}

func (l Labels) Value() (driver.Value, error) {
	return l, nil
}

// GuestApps is a slice of GuestApp that implements sql.Scanner for JSON string parsing.
type GuestApps []GuestApp

func (g *GuestApps) Scan(value interface{}) error {
	if value == nil {
		*g = nil
		return nil
	}
	s, ok := value.(string)
	if !ok {
		return fmt.Errorf("GuestApps.Scan: expected string, got %T", value)
	}
	if s == "" || s == "[]" {
		*g = nil
		return nil
	}
	var result []GuestApp
	if err := json.Unmarshal([]byte(s), &result); err != nil {
		return fmt.Errorf("GuestApps.Scan: failed to unmarshal JSON: %w", err)
	}
	*g = result
	return nil
}

func (g GuestApps) Value() (driver.Value, error) {
	return g, nil
}

// Concerns is a slice of Concern that implements sql.Scanner for DuckDB LIST type.
type Concerns []Concern

func (c *Concerns) Scan(value interface{}) error {
	if value == nil {
		*c = nil
		return nil
	}
	slice, ok := value.([]interface{})
	if !ok {
		return fmt.Errorf("Concerns.Scan: expected []interface{}, got %T", value)
	}
	result := make([]Concern, 0, len(slice))
	for _, item := range slice {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		concern := Concern{
			Id:         toString(m["Id"]),
			Label:      toString(m["Label"]),
			Category:   toString(m["Category"]),
			Assessment: toString(m["Assessment"]),
		}
		result = append(result, concern)
	}
	*c = result
	return nil
}

func (c Concerns) Value() (driver.Value, error) {
	return c, nil
}

// Helper functions for type conversion.

func toString(v interface{}) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func toInt64(v interface{}) int64 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case int64:
		return val
	case int32:
		return int64(val)
	case int:
		return int64(val)
	case float64:
		return int64(val)
	case string:
		var i int64
		_, _ = fmt.Sscanf(val, "%d", &i)
		return i
	}
	return 0
}

func toInt32(v interface{}) int32 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case int32:
		return val
	case int64:
		return int32(val)
	case int:
		return int32(val)
	case float64:
		return int32(val)
	case string:
		var i int32
		_, _ = fmt.Sscanf(val, "%d", &i)
		return i
	}
	return 0
}

func toBool(v interface{}) bool {
	if v == nil {
		return false
	}
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return val == "true" || val == "True" || val == "1" || val == "Yes"
	case int64:
		return val != 0
	case int32:
		return val != 0
	case int:
		return val != 0
	}
	return false
}

// GuestDisks scans guest mount points independently from virtual disks.
type GuestDisks []GuestDisk

func (d *GuestDisks) Scan(value interface{}) error {
	*d = make(GuestDisks, 0)
	if value == nil {
		return nil
	}
	items, ok := value.([]interface{})
	if !ok {
		return fmt.Errorf("GuestDisks.Scan: expected []interface{}, got %T", value)
	}
	for _, item := range items {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		path := toString(m["DiskPath"])
		if strings.TrimSpace(path) == "" {
			continue
		}
		disk := GuestDisk{DiskPath: path, FilesystemType: toString(m["FilesystemType"])}
		if v, ok := m["Capacity"].(int64); ok {
			disk.Capacity = &v
		}
		if v, ok := m["FreeSpace"].(int64); ok {
			disk.FreeSpace = &v
		}
		if disk.Capacity != nil && disk.FreeSpace != nil {
			used := max(*disk.Capacity-*disk.FreeSpace, int64(0))
			disk.UsedSpace = &used
		}
		*d = append(*d, disk)
	}
	return nil
}
