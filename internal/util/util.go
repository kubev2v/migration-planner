package util

import (
	"encoding/json"
	"math"
	"os"

	"github.com/kubev2v/migration-planner/internal/store/model"
)

func GetEnv(key, defaultValue string) string {
	if value, exists := os.LookupEnv(key); exists && len(value) > 0 {
		return value
	}
	return defaultValue
}

// DerefString safely dereferences a string pointer, returning an empty string if the pointer is nil
func DerefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ToStrPtr returns a pointer to the given string
func ToStrPtr(s string) *string {
	return &s
}

// IntPtr returns a pointer to the given int
func IntPtr(i int) *int {
	return &i
}

// Round Method to round to 2 decimals
func Round(f float64) float64 {
	return math.Round(f*100) / 100
}

// BoolPtr returns a pointer to the given bool
func BoolPtr(b bool) *bool {
	return &b
}

// Ptr returns a pointer to the given value
func Ptr[T any](v T) *T { return &v }

// AnyToFloat32 converts a numeric value of unknown type to float32.
// Returns (value, true) for float64, float32, int, and int64 inputs; (0, false) otherwise.
func AnyToFloat32(v any) (float32, bool) {
	switch n := v.(type) {
	case float64:
		return float32(n), true
	case float32:
		return n, true
	case int:
		return float32(n), true
	case int64:
		return float32(n), true
	default:
		return 0, false
	}
}

// GetInventoryVersion returns v2 if JSON has top-level "clusters" or "vcenter_id"; else v1.
func GetInventoryVersion(inventory []byte) int {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(inventory, &keys); err != nil {
		return model.InventoryVersionV1
	}
	if _, ok := keys["clusters"]; ok {
		return model.InventoryVersionV2
	}
	if _, ok := keys["vcenter_id"]; ok {
		return model.InventoryVersionV2
	}
	return model.InventoryVersionV1
}

// ErrEmptyInventory indicates the inventory data is empty
type ErrEmptyInventory struct {
	error
}

// ErrInventoryUnmarshalError indicates the inventory data cannot be unmarshaled (corrupted data)
type ErrInventoryUnmarshalError struct {
	error
}

// ErrNoVMsInInventory indicates the inventory has no VMs (validation failure)
type ErrNoVMsInInventory struct {
	error
}
