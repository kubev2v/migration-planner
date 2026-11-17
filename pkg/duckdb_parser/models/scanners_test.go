package models

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBackingDeviceIDsScan(t *testing.T) {
	tests := []struct {
		name  string
		value interface{}
		want  []string
	}{
		{
			name: "nil",
			want: nil,
		},
		{
			name:  "empty interface slice",
			value: []interface{}{},
			want:  []string{},
		},
		{
			name:  "string slice",
			value: []string{"naa.1", "naa.2"},
			want:  []string{"naa.1", "naa.2"},
		},
		{
			name:  "interface slice",
			value: []interface{}{"naa.1", nil, "naa.2"},
			want:  []string{"naa.1", "naa.2"},
		},
		{
			name:  "valid JSON",
			value: `["naa.1","naa.2"]`,
			want:  []string{"naa.1", "naa.2"},
		},
		{
			name:  "unsupported type",
			value: 42,
			want:  nil,
		},
		{
			name:  "invalid JSON",
			value: `not-json`,
			want:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BackingDeviceIDs{"previous"}
			if err := got.Scan(tt.value); err != nil {
				t.Fatalf("Scan(%#v): %v", tt.value, err)
			}
			if !reflect.DeepEqual([]string(got), tt.want) {
				t.Errorf("Scan(%#v) = %#v, want %#v", tt.value, got, tt.want)
			}
		})
	}
}

func TestDisksScanStoresDatastoreBackingDeviceIDs(t *testing.T) {
	var disks Disks
	value := []interface{}{
		map[string]interface{}{
			"DatastoreBackingDeviceIDs": []interface{}{"naa.1", "naa.2"},
		},
	}

	if err := disks.Scan(value); err != nil {
		t.Fatalf("Disks.Scan() error = %v", err)
	}
	if len(disks) != 1 {
		t.Fatalf("Disks.Scan() returned %d disks, want 1", len(disks))
	}
	want := []string{"naa.1", "naa.2"}
	if !reflect.DeepEqual(disks[0].DatastoreBackingDeviceIDs, want) {
		t.Errorf("DatastoreBackingDeviceIDs = %#v, want %#v", disks[0].DatastoreBackingDeviceIDs, want)
	}
}

func TestGuestDisksScan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  GuestDisks
		fail  bool
	}{
		{name: "nil", want: GuestDisks{}},
		{name: "empty", value: []any{}, want: GuestDisks{}},
		{name: "malformed entries", value: []any{nil, "bad", map[string]any{}}, want: GuestDisks{}},
		{name: "wrong container", value: "bad", fail: true},
		{name: "partial", value: []any{map[string]any{"DiskPath": "/", "FreeSpace": int64(0)}},
			want: GuestDisks{{DiskPath: "/", FreeSpace: guestInt64(0)}}},
		{name: "derived", value: []any{map[string]any{"DiskPath": "/data", "FilesystemType": "ext4", "Capacity": int64(100), "FreeSpace": int64(40)}},
			want: GuestDisks{{DiskPath: "/data", FilesystemType: "ext4", Capacity: guestInt64(100), FreeSpace: guestInt64(40), UsedSpace: guestInt64(60)}}},
		{name: "clamped", value: []any{map[string]any{"DiskPath": "/", "Capacity": int64(1), "FreeSpace": int64(40)}},
			want: GuestDisks{{DiskPath: "/", Capacity: guestInt64(1), FreeSpace: guestInt64(40), UsedSpace: guestInt64(0)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disks := GuestDisks{{DiskPath: "stale"}}
			err := disks.Scan(tc.value)
			if tc.fail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, disks)
		})
	}
}

func guestInt64(v int64) *int64 { return &v }
