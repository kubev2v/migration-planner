package duckdb_parser

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIngestRvTools_NetworkDetails(t *testing.T) {
	for _, withPorts := range []bool{true, false} {
		t.Run(fmt.Sprintf("portSheets=%t", withPorts), func(t *testing.T) {
			ctx := context.Background()
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()
			vms := []map[string]string{
				{"VM ID": "vm-1", "VM": "first", "Host": "host-1", "VI SDK UUID": "vc-1"},
				{"VM ID": "vm-2", "VM": "second", "Host": "host-2", "VI SDK UUID": "vc-1"},
			}
			for _, vm := range vms {
				vm["Cluster"] = "cluster1"
				vm["CPUs"] = "2"
				vm["Memory"] = "4096"
				vm["OS according to the configuration file"] = "Linux"
			}
			headers := []string{"VM ID", "Network", "Mac Address", "NIC label", "Adapter", "Switch", "Connected", "Starts Connected", "Type", "IPv4 Address", "IPv6 Address", "Cluster"}
			nics := []map[string]string{
				{"VM ID": "vm-1", "Network": "shared", "Mac Address": "01", "Switch": "vSwitch0", "IPv4 Address": " 10.0.0.1, 10.0.0.2, ,VM ", "IPv6 Address": "2001:db8::1, fe80::1"},
				{"VM ID": "vm-2", "Network": "shared", "Mac Address": "02", "Switch": "vSwitch0"},
				{"VM ID": "vm-1", "Network": "shared", "Mac Address": "03", "Switch": "dvs-1"},
				{"VM ID": "vm-1", "Network": "management", "Mac Address": "04", "Switch": "dvs-1"},
				{"VM ID": "vm-1", "Network": "unknown", "Mac Address": "05", "Switch": "dvs-1", "IPv4 Address": "VM"},
				{"VM ID": "vm-1", "Network": "ambiguous-standard", "Mac Address": "06", "Switch": "vSwitch0"},
				{"VM ID": "vm-1", "Network": "ambiguous-distributed", "Mac Address": "07", "Switch": "dvs-1"},
				{"VM ID": "vm-1", "Network": "overlap", "Mac Address": "08", "Switch": "same-switch"},
				{"VM ID": "vm-1", "Network": "blank-standard", "Mac Address": "09", "Switch": "same-switch"},
			}
			sheets := []ExcelSheet{
				NewExcelSheet("vInfo", vInfoHeaders, vms),
				NewExcelSheet("vNetwork", headers, nics),
			}
			if withPorts {
				sheets = append(sheets,
					NewExcelSheet("vPort", []string{"Host", "Port Group", "Switch", "VLAN", "VI SDK UUID"}, []map[string]string{
						{"Host": "host-1", "Port Group": "shared", "Switch": "vSwitch0", "VLAN": "0"},
						{"Host": "host-1", "Port Group": "shared", "Switch": "vSwitch0", "VLAN": "0"},
						{"Host": "host-2", "Port Group": "shared", "Switch": "vSwitch0", "VLAN": "200"},
						{"Host": "host-1", "Port Group": "ambiguous-standard", "Switch": "vSwitch0", "VLAN": "10"},
						{"Host": "host-1", "Port Group": "ambiguous-standard", "Switch": "vSwitch0", "VLAN": "20"},
						{"Host": "host-1", "Port Group": "overlap", "Switch": "same-switch", "VLAN": "50"},
						{"Host": "host-1", "Port Group": "blank-standard", "Switch": "same-switch", "VLAN": ""},
						{"Host": "host-2", "Port Group": "management", "Switch": "dvs-1", "VLAN": "200"},
					}),
					NewExcelSheet("dvPort", []string{"Port", "Switch", "VLAN", "VI SDK UUID"}, []map[string]string{
						{"Port": "shared", "Switch": "dvs-1", "VLAN": "10-20,30-40"},
						{"Port": "shared", "Switch": "dvs-2", "VLAN": "300"},
						{"Port": "management", "Switch": "dvs-1", "VLAN": "100"},
						{"Port": "management", "Switch": "dvs-1", "VLAN": "VM"},
						{"Port": "unknown", "Switch": "dvs-1", "VLAN": ""},
						{"Port": "ambiguous-distributed", "Switch": "dvs-1", "VLAN": "30"},
						{"Port": "ambiguous-distributed", "Switch": "dvs-1", "VLAN": "40"},
						{"Port": "overlap", "Switch": "same-switch", "VLAN": "60"},
						{"Port": "blank-standard", "Switch": "same-switch", "VLAN": "70"},
					}),
				)
				// Port sheets carry their own UUID, independently of vInfo.
				for _, sheet := range sheets[2:] {
					for _, row := range sheet.Rows {
						row["VI SDK UUID"] = "vc-ports"
					}
				}
			}
			result, err := parser.IngestRvTools(ctx, createTestExcel(t, sheets...))
			require.NoError(t, err)
			require.True(t, result.IsValid(), "%+v", result.Errors)
			if withPorts {
				for table, want := range map[string]int{"vport": 8, "dvport": 9} {
					var count int
					err := parser.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE "VI SDK UUID" = 'vc-ports'`).Scan(&count)
					require.NoError(t, err)
					assert.Equal(t, want, count, "%s must retain the source vCenter UUID", table)
				}
			}
			got, err := parser.VMs(ctx, Filters{}, Options{})
			require.NoError(t, err)
			require.Len(t, got, 2)
			count := 0
			for _, vm := range got {
				for _, nic := range vm.NICs {
					count++
					wantVLAN := ""
					if withPorts {
						wantVLAN = map[string]string{
							"01": "0",
							"02": "200",
							"03": "10-20,30-40",
							"04": "100",
							"08": "", // Both port-group types match.
							"09": "", // A blank standard row still blocks the distributed VLAN.
						}[nic.MAC]
					}
					assert.Equal(t, wantVLAN, nic.VlanID, "MAC %s", nic.MAC)
					if nic.MAC == "01" {
						assert.Equal(t, []string{"10.0.0.1", "10.0.0.2"}, nic.IPv4Addresses)
						assert.Equal(t, []string{"2001:db8::1", "fe80::1"}, nic.IPv6Addresses)
					} else {
						assert.Empty(t, nic.IPv4Addresses)
						assert.Empty(t, nic.IPv6Addresses)
					}
				}
			}
			assert.Equal(t, 9, count, "VLAN lookup must not multiply or remove NICs")

			require.NoError(t, parser.Cleanup())
			result, err = parser.IngestRvTools(ctx, createTestExcel(t, sheets[:2]...))
			require.NoError(t, err)
			require.True(t, result.IsValid(), "%+v", result.Errors)
			got, err = parser.VMs(ctx, Filters{}, Options{})
			require.NoError(t, err)
			require.Len(t, got, 2)
			for _, vm := range got {
				for _, nic := range vm.NICs {
					assert.Empty(t, nic.VlanID, "previous import's port groups must be cleared")
				}
			}
		})
	}
}

func TestIngestSqlite_NetworkDetails(t *testing.T) {
	for _, hostNetwork := range []string{"present", "null", "empty", "missing-host"} {
		t.Run(hostNetwork, func(t *testing.T) {
			ctx := context.Background()
			parser, _, cleanup := setupTestParser(t, &testValidator{})
			defer cleanup()
			sqlitePath := createTestSQLite(t, "vc-1",
				[]sqliteCluster{{id: "c1", name: "cluster1", datacenter: "dc1"}},
				[]sqliteVM{{id: "vm-1", name: "first", clusterName: "cluster1", ipAddress: "192.0.2.99",
					nics: `[
				{"network":{"id":"standard"},"mac":"AA:01","deviceKey":100},
				{"network":{"id":"distributed"},"mac":"aa:02","deviceKey":101},
				{"network":{"id":"unknown"},"mac":"aa:03","deviceKey":102},
				{"network":{"id":"standard"},"mac":"aa:04","deviceKey":103},
				{"network":{"id":"standard"},"mac":"aa:04","deviceKey":104},
				{"network":{"id":"management"},"mac":"aa:05","deviceKey":105},
				{"network":{"id":"ambiguous"},"mac":"aa:06","deviceKey":106}
			]`,
					guestNetworks: `[
				{"mac":"different-mac","ip":"10.0.0.2","prefix":25,"deviceConfigId":100},
				{"mac":"aa:01","ip":"10.0.0.1","prefix":24,"deviceConfigId":100},
				{"mac":"aa:01","ip":"10.0.0.1","prefix":24,"deviceConfigId":100},
				{"mac":"aa:01","ip":"10.0.0.3","deviceConfigId":100},
				{"mac":"aa:01","ip":"fe80::1","prefix":64,"deviceConfigId":100},
				{"mac":"aa:01","ip":"::ffff:192.0.2.1","prefix":128,"deviceConfigId":100},
				{"mac":"AA:02","ip":"10.0.1.1","prefix":0,"deviceConfigId":-1},
				{"mac":"aa:02","ip":"10.0.9.9","prefix":24,"deviceConfigId":999},
				{"mac":"aa:04","ip":"10.0.4.1","prefix":24,"deviceConfigId":-1},
				{"mac":"aa:06","ip":"10.0.6.1","prefix":24,"deviceConfigId":106}
			]`,
				}})
			src, err := sql.Open("duckdb", "")
			require.NoError(t, err)
			defer func() { _ = src.Close() }()
			_, err = src.Exec(fmt.Sprintf("ATTACH '%s' AS dst (TYPE sqlite)", sqlitePath))
			require.NoError(t, err)
			_, err = src.Exec(`UPDATE dst.Host SET Network = '{"portGroups":[{"name":"shared","vlanId":0},{"name":"management","vlanId":100},{"name":"ambiguous","vlanId":200},{"name":"ambiguous","vlanId":300}]}'`)
			require.NoError(t, err)
			_, err = src.Exec(`INSERT INTO dst.Network VALUES
		('standard', 'shared', '{"kind":"","id":""}', ''),
		('distributed', 'shared', '{"id":"dvs-1"}', '10-20,30-40'),
		('unknown', 'shared', '{"id":"dvs-2"}', ''),
		('management', 'management', NULL, ''),
		('ambiguous', 'ambiguous', NULL, '')`)
			require.NoError(t, err)
			switch hostNetwork {
			case "null":
				_, err = src.Exec(`UPDATE dst.Host SET Network = NULL`)
			case "empty":
				_, err = src.Exec(`UPDATE dst.Host SET Network = '{}'`)
			case "missing-host":
				_, err = src.Exec(`UPDATE dst.VM SET Host = 'missing-host'`)
			}
			require.NoError(t, err)
			_, err = src.Exec("DETACH dst")
			require.NoError(t, err)
			result, err := parser.IngestSqlite(ctx, sqlitePath)
			require.NoError(t, err)
			var portCount int
			err = parser.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dvport WHERE "VI SDK UUID" = 'vc-1'`).Scan(&portCount)
			require.NoError(t, err)
			assert.Equal(t, 2, portCount, "distributed ports must retain the source vCenter UUID")
			if hostNetwork == "missing-host" {
				require.Len(t, result.Errors, 1)
				require.Equal(t, CodeMissingCluster, result.Errors[0].Code)
			} else {
				require.True(t, result.IsValid(), "%+v", result.Errors)
			}
			got, err := parser.VMs(ctx, Filters{}, Options{})
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Len(t, got[0].NICs, 7)
			standardVLAN := ""
			if hostNetwork == "present" {
				standardVLAN = "0"
			}
			gotMACs := make([]string, 0, len(got[0].NICs))
			for _, nic := range got[0].NICs {
				gotMACs = append(gotMACs, nic.MAC)
				switch nic.MAC {
				case "AA:01":
					assert.Equal(t, "standard", nic.Type)
					assert.Equal(t, standardVLAN, nic.VlanID)
					assert.Equal(t, []string{"10.0.0.1/24", "10.0.0.2/25", "10.0.0.3"}, nic.IPv4Addresses)
					assert.Equal(t, []string{"::ffff:192.0.2.1/128", "fe80::1/64"}, nic.IPv6Addresses)
				case "aa:02":
					assert.Equal(t, "distributed", nic.Type)
					assert.Equal(t, "10-20,30-40", nic.VlanID)
					assert.Equal(t, []string{"10.0.1.1/0"}, nic.IPv4Addresses)
					assert.Empty(t, nic.IPv6Addresses)
				case "aa:03":
					assert.Empty(t, nic.VlanID)
					assert.Empty(t, nic.IPv4Addresses)
					assert.Empty(t, nic.IPv6Addresses)
				case "aa:05":
					assert.Equal(t, "standard", nic.Type)
					if hostNetwork == "present" {
						assert.Equal(t, "100", nic.VlanID)
					} else {
						assert.Empty(t, nic.VlanID)
					}
					assert.Empty(t, nic.IPv4Addresses)
					assert.Empty(t, nic.IPv6Addresses)
				case "aa:04":
					assert.Equal(t, standardVLAN, nic.VlanID)
					assert.Empty(t, nic.IPv4Addresses, "duplicate MACs must not receive ambiguous addresses")
				case "aa:06":
					assert.Equal(t, "standard", nic.Type)
					assert.Empty(t, nic.VlanID, "duplicate port-group names must leave VLAN unknown without dropping adapters")
					assert.Equal(t, []string{"10.0.6.1/24"}, nic.IPv4Addresses)
					assert.Empty(t, nic.IPv6Addresses)
				}
			}
			assert.ElementsMatch(t, []string{"AA:01", "aa:02", "aa:03", "aa:04", "aa:04", "aa:05", "aa:06"}, gotMACs)
		})
	}
}
