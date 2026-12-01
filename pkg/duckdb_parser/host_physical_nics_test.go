package duckdb_parser

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
)

var hostNICInputs struct {
	rvtools           string
	additionalRVTools string
	withoutNICs       string
	ambiguousHosts    string
	forklift          string
}

func prepareHostNICInputs(t *testing.T) {
	t.Helper()
	hostNICInputs.rvtools = createTestExcel(t,
		NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
			{"VM ID": "vm-1", "VM": "vm", "Host": "esxi-1", "Cluster": "cluster", "VI SDK UUID": "vc"},
		}),
		NewExcelSheet("vHost", vHostHeaders, []map[string]string{
			{"Host": "esxi-1", "Object ID": "host-1"},
			{"Host": "esxi-2", "Object ID": "host-2"},
		}),
		NewExcelSheet("vNIC", []string{"Host", "Network Device", "Speed"}, []map[string]string{
			{"Host": "esxi-1", "Network Device": "vmnic0", "Speed": "10000"},
			{"Host": "esxi-1", "Network Device": "vmnic1", "Speed": "0"},
			{"Host": "esxi-1", "Network Device": "vmnic2", "Speed": ""},
			{"Host": "esxi-1", "Network Device": "vmnic3", "Speed": "invalid"},
			{"Host": "esxi-2", "Network Device": "vmnic0", "Speed": "25000"},
		}),
	)
	hostNICInputs.additionalRVTools = createTestExcel(t,
		NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
			{"VM ID": "vm-second", "VM": "second", "Host": "esxi-3", "Cluster": "cluster", "VI SDK UUID": "vc"},
		}),
		NewExcelSheet("vHost", vHostHeaders, []map[string]string{
			{"Host": "esxi-3", "Object ID": "host-3"},
		}),
		NewExcelSheet("vNIC", []string{"Host", "Network Device", "Speed"}, []map[string]string{
			{"Host": "esxi-3", "Network Device": "vmnic0", "Speed": "1000"},
		}),
	)
	hostNICInputs.withoutNICs = createTestExcelWithCustomHeaders(t,
		[]string{"VM ID", "VM", "Cluster", "VI SDK UUID"},
		[]map[string]string{{"VM ID": "vm-2", "VM": "new", "Cluster": "cluster", "VI SDK UUID": "vc"}},
	)
	hostNICInputs.ambiguousHosts = createTestExcel(t,
		NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
			{"VM ID": "vm-ambiguous", "VM": "ambiguous", "Host": "shared-name", "Cluster": "cluster", "VI SDK UUID": "vc"},
			{"VM ID": "vm-unresolved", "VM": "unresolved", "Host": "missing-host", "Cluster": "cluster", "VI SDK UUID": "vc"},
		}),
		NewExcelSheet("vHost", vHostHeaders, []map[string]string{
			{"Host": "shared-name", "Object ID": "host-10"},
			{"Host": "shared-name", "Object ID": "host-20"},
		}),
		NewExcelSheet("vNIC", []string{"Host", "Network Device", "Speed"}, []map[string]string{
			{"Host": "shared-name", "Network Device": "vmnic0", "Speed": "10000"},
			{"Host": "missing-host", "Network Device": "vmnic1", "Speed": "1000"},
		}),
	)
	hostNICInputs.forklift = createTestSQLite(t, "vc",
		[]sqliteCluster{{id: "cluster", name: "cluster", datacenter: "dc"}},
		[]sqliteVM{{id: "vm-1", name: "vm", clusterName: "cluster"}},
	)

	_, db, cleanup := setupTestParser(t, nil)
	defer cleanup()
	_, err := db.Exec(fmt.Sprintf("ATTACH '%s' AS fixture (TYPE sqlite)", escapeSQLString(hostNICInputs.forklift)))
	require.NoError(t, err)
	_, err = db.Exec(`
        UPDATE fixture.Host SET Network = '{"pNICs":[
            {"key":"vmnic0","linkSpeed":10000},
            {"key":"vmnic1","linkSpeed":0},
            {"key":"vmnic2"},
            {"key":"vmnic3","linkSpeed":null}
        ]}';
        INSERT INTO fixture.Host (ID, Network) VALUES
            ('host-2', '{"pNICs":[{"key":"vmnic0","linkSpeed":25000}]}'),
            ('host-3', '{"pNICs":[]}'),
            ('host-4', '{}'),
            ('host-5', '{"pNICs":null}');
    `)
	require.NoError(t, err)
	_, err = db.Exec("DETACH fixture")
	require.NoError(t, err)
}

var _ = Describe("Host physical NIC ingestion", func() {
	var (
		parser *Parser
		db     *sql.DB
		ctx    context.Context
	)

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		db, err = sql.Open("duckdb", "")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		parser = New(db, nil)
		Expect(parser.Init()).To(Succeed())
		_, err = db.Exec(`CREATE TABLE tag_categories (id VARCHAR, name VARCHAR)`)
		Expect(err).NotTo(HaveOccurred())
	})

	It("keeps ambiguous and missing RVTools host identities unknown", func() {
		result, err := parser.IngestRvTools(ctx, hostNICInputs.ambiguousHosts)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)
		var count int
		Expect(db.QueryRow(`SELECT COUNT(*) FROM vnic WHERE "Host ID" IS NULL AND "Host" IN ('shared-name', 'missing-host')`).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(2))
		Expect(db.QueryRow(`SELECT COUNT(*) FROM vinfo WHERE "Host ID" IS NULL`).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(2))
	})

	for _, source := range []string{"RVTools", "Forklift"} {
		Context(source, func() {
			BeforeEach(func() {
				var result ValidationResult
				var err error
				if source == "RVTools" {
					result, err = parser.IngestRvTools(ctx, hostNICInputs.rvtools)
				} else {
					result, err = parser.IngestSqlite(ctx, hostNICInputs.forklift)
				}
				Expect(err).NotTo(HaveOccurred())
				Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)
			})

			It("retains host and NIC identities and stores unavailable speeds as NULL", func() {
				rows, err := db.Query(`SELECT "Host ID", "Network Device", "Speed" FROM vnic ORDER BY "Host ID", "Network Device"`)
				Expect(err).NotTo(HaveOccurred())
				DeferCleanup(rows.Close)

				type record struct {
					host, id string
					speed    sql.NullInt32
				}
				var got []record
				for rows.Next() {
					var nic record
					Expect(rows.Scan(&nic.host, &nic.id, &nic.speed)).To(Succeed())
					got = append(got, nic)
				}
				Expect(rows.Err()).NotTo(HaveOccurred())
				Expect(got).To(Equal([]record{
					{"host-1", "vmnic0", sql.NullInt32{Int32: 10000, Valid: true}},
					{"host-1", "vmnic1", sql.NullInt32{}},
					{"host-1", "vmnic2", sql.NullInt32{}},
					{"host-1", "vmnic3", sql.NullInt32{}},
					{"host-2", "vmnic0", sql.NullInt32{Int32: 25000, Valid: true}},
				}))
			})

			It("retains the VM's owning host ID", func() {
				var hostID string
				Expect(db.QueryRow(`SELECT "Host ID" FROM vinfo WHERE "VM ID" = 'vm-1'`).Scan(&hostID)).To(Succeed())
				Expect(hostID).To(Equal("host-1"))
			})

			It("clears collected NICs before an RVTools import without a vNIC sheet", func() {
				Expect(parser.Cleanup()).To(Succeed())
				result, err := parser.IngestRvTools(ctx, hostNICInputs.withoutNICs)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

				var count int
				Expect(db.QueryRow(`SELECT COUNT(*) FROM vnic`).Scan(&count)).To(Succeed())
				Expect(count).To(BeZero())
			})

			if source == "Forklift" {
				It("does not create NIC records for empty, missing, or null pNIC lists", func() {
					var count int
					Expect(db.QueryRow(`SELECT COUNT(*) FROM vnic WHERE "Host ID" IN ('host-3', 'host-4', 'host-5')`).Scan(&count)).To(Succeed())
					Expect(count).To(BeZero())
				})
			}

			if source == "RVTools" {
				It("keeps existing NICs when importing another workbook", func() {
					result, err := parser.IngestRvTools(ctx, hostNICInputs.additionalRVTools)
					Expect(err).NotTo(HaveOccurred())
					Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

					var count, speed int
					Expect(db.QueryRow(`SELECT COUNT(*) FROM vnic`).Scan(&count)).To(Succeed())
					Expect(count).To(Equal(6))
					Expect(db.QueryRow(`SELECT "Speed" FROM vnic WHERE "Host ID" = 'host-3'`).Scan(&speed)).To(Succeed())
					Expect(speed).To(Equal(1000))
				})
			}
		})
	}
})

var _ = Describe("Network configuration", func() {
	var (
		parser *Parser
		db     *sql.DB
		ctx    context.Context
	)

	BeforeEach(func() {
		var err error
		db, err = sql.Open("duckdb", "")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		ctx = context.Background()
		parser = New(db, nil)
		Expect(parser.Init()).To(Succeed())
		_, err = db.Exec("CREATE TABLE tag_categories (id VARCHAR, name VARCHAR)")
		Expect(err).NotTo(HaveOccurred())
	})

	It("initializes missing configuration tables without losing existing records", func() {

		_, err := db.Exec(`
    DROP TABLE physical_nic_connections;
    DROP TABLE host_network_policies;
    INSERT INTO vinfo ("VM ID", "VM") VALUES ('vm-1', 'saved-vm');
`)
		Expect(err).NotTo(HaveOccurred())

		Expect(parser.Init()).To(Succeed())
		Expect(parser.Init()).To(Succeed())

		query, err := parser.builder.NetworkTopologyQuery()
		Expect(err).NotTo(HaveOccurred())

		var count int
		Expect(db.QueryRow("WITH " + query + " SELECT COUNT(*) FROM network_physical_nic_connections").Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
		Expect(db.QueryRow("WITH " + query + " SELECT COUNT(*) FROM network_host_network_policies").Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())

		var name string
		Expect(db.QueryRow(`SELECT "VM" FROM vinfo WHERE "VM ID" = 'vm-1'`).Scan(&name)).To(Succeed())
		Expect(name).To(Equal("saved-vm"))
	})

	It("deduplicates repeated configuration and clears it during parser cleanup", func() {
		_, err := db.Exec(`INSERT INTO physical_nic_connections ("Host ID", "NIC", "Switch") VALUES
    ('host-1', 'key1', 'switch0'),
    ('host-1', 'key1', 'switch0');
INSERT INTO host_network_policies ("Host ID", "Switch", "Switch Type", "Teaming") VALUES
    ('host-1', 'switch0', 'standard', '{"policy":"failover_explicit"}');`)
		Expect(err).NotTo(HaveOccurred())
		query, err := parser.builder.NetworkTopologyQuery()
		Expect(err).NotTo(HaveOccurred())
		var count int
		Expect(db.QueryRow("WITH " + query + " SELECT COUNT(*) FROM network_physical_nic_connections").Scan(&count)).To(Succeed())
		Expect(count).To(Equal(1))
		Expect(parser.Cleanup()).To(Succeed())
		Expect(db.QueryRow(`SELECT (SELECT COUNT(*) FROM physical_nic_connections) + (SELECT COUNT(*) FROM host_network_policies)`).Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})

	Context("RVTools", func() {
		var sheets []ExcelSheet

		BeforeEach(func() {
			sheets = []ExcelSheet{
				NewExcelSheet("vInfo", vInfoHeaders, []map[string]string{
					{"VM ID": "vm-1", "VM": "first", "Host": "esxi-1", "Cluster": "cluster", "VI SDK UUID": "vc"},
				}),
				NewExcelSheet("vHost", vHostHeaders, []map[string]string{
					{"Host": "esxi-1", "Object ID": "host-1"},
				}),
			}
		})

		DescribeTable("retains networking when optional headers are absent", func(expectedUplink, expectedObjectID string) {
			nicHeaders := []string{"Host", "Network Device", "Speed", "Switch"}
			if expectedUplink != "" {
				nicHeaders = append(nicHeaders, "Uplink port")
			}

			portHeaders := []string{"Port", "Switch", "VLAN", "Policy", "Active Uplink", "Standby Uplink"}
			if expectedObjectID != "" {
				portHeaders = append(portHeaders, "Object ID")
			}

			sheets = append(sheets,
				NewExcelSheet("vNIC", nicHeaders, []map[string]string{
					{"Host": "esxi-1", "Network Device": "vmnic0", "Speed": "10000", "Switch": "distributed", "Uplink port": "Uplink 2"},
				}),
				NewExcelSheet("dvPort", portHeaders, []map[string]string{
					{"Port": "storage", "Switch": "distributed", "VLAN": "100", "Policy": "loadbalance_srcid", "Active Uplink": "Uplink 2, Uplink 1", "Standby Uplink": "VM", "Object ID": "dpg-1"},
				}),
				NewExcelSheet("dvSwitch", []string{"Switch", "LACP Name", "LACP Mode", "LACP Load Balance Alg."}, []map[string]string{
					{"Switch": "distributed", "LACP Name": "lag1", "LACP Mode": "active", "LACP Load Balance Alg.": "srcDestIp"},
				}),
			)
			path := createTestExcel(GinkgoTB(), sheets...)

			result, err := parser.IngestRvTools(ctx, path)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

			var hostID, device, switchName string
			var uplink sql.NullString
			row := db.QueryRow(`
				SELECT "Host ID", "NIC", "Switch", "Uplink" FROM physical_nic_connections
			`)
			Expect(row.Scan(&hostID, &device, &switchName, &uplink)).To(Succeed())
			Expect(hostID).To(Equal("host-1"))
			Expect(device).To(Equal("vmnic0"))
			Expect(switchName).To(Equal("distributed"))
			Expect(uplink).To(Equal(sql.NullString{String: expectedUplink, Valid: expectedUplink != ""}))

			var portName, teaming string
			var objectID sql.NullString
			row = db.QueryRow(`
				SELECT "Port Group", "Port Group ID", CAST("Teaming" AS VARCHAR)
				FROM host_network_policies WHERE "Host ID" = 'host-1' AND "Port Group" = 'storage'
			`)
			Expect(row.Scan(&portName, &objectID, &teaming)).To(Succeed())
			Expect(portName).To(Equal("storage"))
			Expect(objectID).To(Equal(sql.NullString{String: expectedObjectID, Valid: expectedObjectID != ""}))
			Expect(teaming).To(MatchJSON(`{
			    "policy": "loadbalance_srcid",
			    "activeUplinks": ["Uplink 2", "Uplink 1"]
			}`))

			var lacp string
			row = db.QueryRow(`
				SELECT CAST("LACP" AS VARCHAR) FROM host_network_policies
				WHERE "Host ID" = 'host-1' AND "LACP" IS NOT NULL
			`)
			Expect(row.Scan(&lacp)).To(Succeed())
			Expect(lacp).To(MatchJSON(`[{
			    "name": "lag1",
			    "mode": "active",
			    "loadBalanceAlgorithm": "srcDestIp"
			}]`))
		},
			Entry("both headers present", "Uplink 2", "dpg-1"),
			Entry("distributed port-group ID header absent", "Uplink 2", ""),
			Entry("uplink header absent", "", "dpg-1"),
			Entry("both headers absent", "", ""),
		)

		Context("when switches share a name", func() {
			var distributedSwitches ExcelSheet

			BeforeEach(func() {
				sheets = append(sheets,
					NewExcelSheet("vNIC", []string{"Host", "Network Device", "Speed", "Switch"}, []map[string]string{
						{"Host": "esxi-1", "Network Device": "vmnic0", "Speed": "10000", "Switch": "shared"},
					}),
					NewExcelSheet("dvPort", []string{"Port", "Switch", "VLAN", "Policy", "Active Uplink", "Standby Uplink"}, []map[string]string{
						{"Port": "storage", "Switch": "shared", "VLAN": "100", "Policy": "loadbalance_srcid", "Active Uplink": "Uplink 1"},
					}),
				)
				distributedSwitches = NewExcelSheet("dvSwitch", []string{"Switch", "Datacenter", "Object ID", "LACP Name", "LACP Mode", "LACP Load Balance Alg."}, []map[string]string{
					{"Switch": "shared", "Datacenter": "east", "Object ID": "dvs-1", "LACP Name": "lag1", "LACP Mode": "active", "LACP Load Balance Alg.": "srcDestIp"},
				})
			})

			It("keeps the reported NIC connection without attaching ambiguous distributed policies", func() {
				distributedSwitches.Rows = append(distributedSwitches.Rows,
					map[string]string{"Switch": "shared", "Datacenter": "west", "Object ID": "dvs-2", "LACP Name": "lag2"},
				)
				sheets = append(sheets, distributedSwitches)
				path := createTestExcel(GinkgoTB(), sheets...)

				result, err := parser.IngestRvTools(ctx, path)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

				var switchName string
				row := db.QueryRow(`SELECT "Switch" FROM physical_nic_connections WHERE "Host ID" = 'host-1'`)
				Expect(row.Scan(&switchName)).To(Succeed())
				Expect(switchName).To(Equal("shared"))

				var policies int
				row = db.QueryRow(`SELECT COUNT(*) FROM host_network_policies WHERE "Host ID" = 'host-1'`)
				Expect(row.Scan(&policies)).To(Succeed())
				Expect(policies).To(BeZero())
			})

			DescribeTable("keeps distributed policies off a NIC on a standard switch", func(standardSheet ExcelSheet, expectedStandardPolicies int) {
				sheets = append(sheets, distributedSwitches, standardSheet)
				path := createTestExcel(GinkgoTB(), sheets...)

				result, err := parser.IngestRvTools(ctx, path)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

				var standardPolicies, distributedPolicies int
				row := db.QueryRow(`
					SELECT COUNT(*) FILTER (WHERE "Switch Type" = 'standard'),
					       COUNT(*) FILTER (WHERE "Switch Type" = 'distributed')
					FROM host_network_policies WHERE "Host ID" = 'host-1'
				`)
				Expect(row.Scan(&standardPolicies, &distributedPolicies)).To(Succeed())
				Expect(standardPolicies).To(Equal(expectedStandardPolicies))
				Expect(distributedPolicies).To(BeZero())
			},
				Entry("vSwitch reports a policy",
					NewExcelSheet("vSwitch", []string{"Host", "Switch", "MTU", "Policy"}, []map[string]string{
						{"Host": "esxi-1", "Switch": "shared", "MTU": "1500", "Policy": "failover_explicit"},
					}), 1,
				),
				Entry("only vSwitch identifies it and the policy header is absent",
					NewExcelSheet("vSwitch", []string{"Host", "Switch", "MTU"}, []map[string]string{
						{"Host": "esxi-1", "Switch": "shared", "MTU": "1500"},
					}), 0,
				),
				Entry("only vPort identifies it and the policy header is absent",
					NewExcelSheet("vPort", []string{"Host", "Port Group", "Switch", "VLAN"}, []map[string]string{
						{"Host": "esxi-1", "Port Group": "management", "Switch": "shared", "VLAN": "0"},
					}), 0,
				),
			)
		})
	})

	Context("Forklift SQLite", func() {
		var path string

		BeforeEach(func() {
			clusters := []sqliteCluster{{id: "cluster", name: "cluster", datacenter: "dc"}}
			vms := []sqliteVM{{id: "vm-1", name: "first", clusterName: "cluster"}}
			path = createTestSQLite(GinkgoTB(), "vc", clusters, vms)

			_, err := db.Exec(fmt.Sprintf("ATTACH '%s' AS fixture (TYPE sqlite)", escapeSQLString(path)))
			Expect(err).NotTo(HaveOccurred())

			_, err = db.Exec(`
				ALTER TABLE fixture.Network ADD COLUMN Host VARCHAR;
				ALTER TABLE fixture.Network ADD COLUMN Teaming VARCHAR;
				ALTER TABLE fixture.Network ADD COLUMN LACP VARCHAR;
			`)
			Expect(err).NotTo(HaveOccurred())
		})

		It("joins standard NICs and port groups by their keys and keeps their teaming policies", func() {
			const hostNetwork = `{
			    "pNICs": [
			        {"key": "nic-key", "device": "vmnic0", "linkSpeed": 10000},
			        {"key": "other-key", "device": "nic-key", "linkSpeed": 10000}
			    ],
			    "switches": [
			        {"key": "switch-key", "name": "vSwitch0", "pNICs": ["nic-key"],
			         "teaming": {"policy": "failover_explicit"}}
			    ],
			    "portGroups": [
			        {"key": "group-key", "name": "management", "vSwitch": "switch-key",
			         "teaming": {"policy": "loadbalance_srcid"}}
			    ]
			}`
			_, err := db.Exec(`UPDATE fixture.Host SET Network = ? WHERE ID = 'host-1'`, hostNetwork)
			Expect(err).NotTo(HaveOccurred())
			_, err = db.Exec("DETACH fixture")
			Expect(err).NotTo(HaveOccurred())

			result, err := parser.IngestSqlite(ctx, path)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

			var nicKey, switchID string
			row := db.QueryRow(`
				SELECT "NIC", "Switch ID" FROM physical_nic_connections
				WHERE "Host ID" = 'host-1' AND "Switch Type" = 'standard'
			`)
			Expect(row.Scan(&nicKey, &switchID)).To(Succeed())
			Expect(nicKey).To(Equal("nic-key"))
			Expect(switchID).To(Equal("switch-key"))

			var switchPolicy, groupPolicy string
			row = db.QueryRow(`
				SELECT CAST("Teaming" AS VARCHAR) FROM host_network_policies
				WHERE "Host ID" = 'host-1' AND "Switch ID" = 'switch-key' AND "Port Group ID" IS NULL
			`)
			Expect(row.Scan(&switchPolicy)).To(Succeed())
			Expect(switchPolicy).To(MatchJSON(`{"policy": "failover_explicit"}`))

			row = db.QueryRow(`
				SELECT CAST("Teaming" AS VARCHAR) FROM host_network_policies
				WHERE "Host ID" = 'host-1' AND "Switch ID" = 'switch-key' AND "Port Group ID" = 'group-key'
			`)
			Expect(row.Scan(&groupPolicy)).To(Succeed())
			Expect(groupPolicy).To(MatchJSON(`{"policy": "loadbalance_srcid"}`))
		})

		It("joins distributed NICs by host and device and keeps switch and port-group configuration", func() {
			const hostNetwork = `{
			    "pNICs": [
			        {"key": "nic-key", "device": "vmnic0", "linkSpeed": 10000},
			        {"key": "vmnic0", "device": "vmnic1", "linkSpeed": 10000}
			    ]
			}`
			_, err := db.Exec(`UPDATE fixture.Host SET Network = ? WHERE ID = 'host-1'`, hostNetwork)
			Expect(err).NotTo(HaveOccurred())

			_, err = db.Exec(`
				INSERT INTO fixture.Network (ID, Name, Variant, Host, DVSwitch, Teaming, LACP)
				VALUES
				    ('dvs-1', 'distributed', 'DvSwitch',
				     '[{"Host": {"id": "host-1"}, "pNICLinks": [
				         {"device": "vmnic0", "uplinkPortKey": "42", "uplinkPortGroupKey": "uplinks"}
				     ]}]', NULL,
				     '{"policy": "loadbalance_srcid"}',
				     '[{"name": "lag1", "mode": "active", "loadBalanceAlgorithm": "srcDestIp"}]'),
				    ('dpg-1', 'storage', 'DvPortGroup', NULL, '{"id": "dvs-1"}',
				     '{"inherited": false, "activeUplinks": ["Uplink 2", "Uplink 1"], "standbyUplinks": []}', NULL)
			`)
			Expect(err).NotTo(HaveOccurred())
			_, err = db.Exec("DETACH fixture")
			Expect(err).NotTo(HaveOccurred())

			result, err := parser.IngestSqlite(ctx, path)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsValid()).To(BeTrue(), "%v", result.Errors)

			var nicKey, switchID, uplinkKey, uplinkGroupKey string
			row := db.QueryRow(`
				SELECT "NIC", "Switch ID", "Uplink Port Key", "Uplink Port Group Key"
				FROM physical_nic_connections WHERE "Host ID" = 'host-1' AND "Switch Type" = 'distributed'
			`)
			Expect(row.Scan(&nicKey, &switchID, &uplinkKey, &uplinkGroupKey)).To(Succeed())
			Expect(nicKey).To(Equal("nic-key"))
			Expect(switchID).To(Equal("dvs-1"))
			Expect(uplinkKey).To(Equal("42"))
			Expect(uplinkGroupKey).To(Equal("uplinks"))

			var switchPolicy, lacp, groupPolicy string
			row = db.QueryRow(`
				SELECT CAST("Teaming" AS VARCHAR), CAST("LACP" AS VARCHAR)
				FROM host_network_policies
				WHERE "Host ID" = 'host-1' AND "Switch ID" = 'dvs-1' AND "Port Group ID" IS NULL
			`)
			Expect(row.Scan(&switchPolicy, &lacp)).To(Succeed())
			Expect(switchPolicy).To(MatchJSON(`{"policy": "loadbalance_srcid"}`))
			Expect(lacp).To(MatchJSON(`[{
			    "name": "lag1",
			    "mode": "active",
			    "loadBalanceAlgorithm": "srcDestIp"
			}]`))

			row = db.QueryRow(`
				SELECT CAST("Teaming" AS VARCHAR) FROM host_network_policies
				WHERE "Host ID" = 'host-1' AND "Switch ID" = 'dvs-1' AND "Port Group ID" = 'dpg-1'
			`)
			Expect(row.Scan(&groupPolicy)).To(Succeed())
			Expect(groupPolicy).To(MatchJSON(`{
			    "inherited": false,
			    "activeUplinks": ["Uplink 2", "Uplink 1"],
			    "standbyUplinks": []
			}`))
		})
	})

	DescribeTable("recognizes critical statements by their SQL prefix", func(statement string, critical bool) {
		Expect(isCriticalStatement(statement)).To(Equal(critical))
	},
		Entry("extension load", "LOAD excel;", true),
		Entry("metadata insert", "INSERT INTO vm_metadata SELECT 1;", true),
		Entry("optional LACP column", `INSERT INTO host_network_policies SELECT "LACP Load Balance Alg." FROM optional_sheet;`, false),
	)
})
