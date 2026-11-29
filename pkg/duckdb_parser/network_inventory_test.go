package duckdb_parser

import (
	"context"
	"fmt"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"

	"github.com/kubev2v/migration-planner/pkg/inventory"
)

func TestNICCountDefault(t *testing.T) {
	_, db, cleanup := setupTestParser(t, nil)
	defer cleanup()
	_, err := db.Exec(`INSERT INTO vinfo ("VM ID", "VM") VALUES ('vm-default', 'default-vm')`)
	require.NoError(t, err)
	var count int32
	require.NoError(t, db.QueryRow(`SELECT "NICs" FROM vinfo WHERE "VM ID"='vm-default'`).Scan(&count))
	require.Zero(t, count)
}

func TestIngestRvTools_NICInventory(t *testing.T) {
	parser, db, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()
	vms := []map[string]string{{"VM": "many-nics", "VM ID": "vm-1", "Cluster": "cluster-1", "VI SDK UUID": "vc-1", "NICs": "10"}}
	sheets := defaultStandardSheets(vms, nil)
	headers := append(append([]string{}, vInfoHeaders...), "NICs")
	sheets[0] = NewExcelSheet("vInfo", headers, vms)
	nicHeaders := []string{"VM ID", "Network", "Mac Address", "NIC label", "Adapter", "Switch", "Connected", "Starts Connected", "Type", "IPv4 Address", "IPv6 Address", "Cluster"}
	var nics []map[string]string
	for i := 0; i < 10; i++ {
		nics = append(nics, map[string]string{
			"VM ID": "vm-1", "Network": "Production", "Mac Address": fmt.Sprintf("00:50:56:00:00:%02x", i),
			"NIC label": fmt.Sprintf("Network adapter %d", i+1), "Adapter": "Vmxnet3", "Switch": "switch-1",
			"Connected": "false", "Starts Connected": "false", "Type": "distributed", "Cluster": "cluster-1",
		})
	}
	sheets = append(sheets, NewExcelSheet("vNetwork", nicHeaders, nics))
	result, err := parser.IngestRvTools(context.Background(), createTestExcel(t, sheets...))
	require.NoError(t, err)
	require.True(t, result.IsValid(), "%v", result.Errors)
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM vnetwork WHERE "VM ID"='vm-1' AND "Adapter"='Vmxnet3' AND "Network"='Production' AND NOT "Connected" AND NOT "Starts Connected"`).Scan(&count))
	require.Equal(t, 10, count, "separate NICs sharing one network must survive, including more than eight")
	require.NoError(t, db.QueryRow(`SELECT "NICs" FROM vinfo WHERE "VM ID"='vm-1'`).Scan(&count))
	require.Equal(t, 10, count)
	vmsOut, err := parser.VMs(context.Background(), Filters{}, Options{})
	require.NoError(t, err)
	require.Len(t, vmsOut, 1)
	require.Len(t, vmsOut[0].NICs, 10)
	require.Equal(t, "Vmxnet3", vmsOut[0].NICs[0].Adapter)
	require.Equal(t, "Production", vmsOut[0].NICs[0].Network.ID)
}

func TestIngestRvTools_NICCountWithoutNetworkSheet(t *testing.T) {
	parser, db, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()
	vms := []map[string]string{{"VM": "count-only", "VM ID": "vm-1", "Cluster": "cluster-1", "VI SDK UUID": "vc-1", "NICs": "3"}}
	sheets := defaultStandardSheets(vms, nil)
	sheets[0] = NewExcelSheet("vInfo", append(append([]string{}, vInfoHeaders...), "NICs"), vms)
	result, err := parser.IngestRvTools(context.Background(), createTestExcel(t, sheets...))
	require.NoError(t, err)
	require.True(t, result.IsValid())
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM vnetwork`).Scan(&count))
	require.Zero(t, count, "an absent detail sheet cannot establish that the VM has zero adapters")
	found := false
	for _, warning := range result.Warnings {
		found = found || warning.Code == CodeEmptyNICs
	}
	require.True(t, found)
	require.NoError(t, db.QueryRow(`SELECT "NICs" FROM vinfo WHERE "VM ID"='vm-1'`).Scan(&count))
	require.Equal(t, 3, count)
}

func TestIngestRvTools_UnknownAndZeroNICCounts(t *testing.T) {
	parser, db, cleanup := setupTestParser(t, &testValidator{})
	defer cleanup()
	var vms []map[string]string
	for _, value := range []string{"0", "", "VM"} {
		vms = append(vms, map[string]string{"VM": "vm-" + value, "VM ID": "vm-" + value, "Cluster": "cluster-1", "VI SDK UUID": "vc-1", "NICs": value})
	}
	sheets := defaultStandardSheets(vms, nil)
	sheets[0] = NewExcelSheet("vInfo", append(append([]string{}, vInfoHeaders...), "NICs"), vms)
	result, err := parser.IngestRvTools(context.Background(), createTestExcel(t, sheets...))
	require.NoError(t, err)
	require.True(t, result.IsValid())
	for _, vm := range vms {
		var count int32
		require.NoError(t, db.QueryRow(`SELECT "NICs" FROM vinfo WHERE "VM ID"=?`, vm["VM ID"]).Scan(&count))
		require.Zero(t, count)
	}
}

var _ = Describe("Assessment network inventory", func() {
	It("reports attached networks across all discovered VMs while preserving group filtering", func() {
		parser, db, cleanup := setupTestParser(GinkgoTB(), nil)
		DeferCleanup(cleanup)

		_, err := db.Exec(`
			INSERT INTO vcluster ("Name", "Object ID") VALUES
				('test-cluster', 'cluster-a'),
				('appliance-only-cluster', 'cluster-b');

			INSERT INTO vinfo ("VM ID", "VM", "Cluster", "migration_excluded") VALUES
				('vm-1', 'appliance', 'test-cluster', true),
				('vm-2', 'workload-1', 'test-cluster', false),
				('vm-3', 'workload-2', 'test-cluster', false),
				('vm-4', 'other-appliance', 'appliance-only-cluster', true);

			INSERT INTO dvport ("Port", "Switch", "VLAN") VALUES
				('VM Network', 'dvSwitch-1', '100'),
				('Other Network', 'dvSwitch-2', '200'),
				('Unused Network', 'dvSwitch-2', '201');

			INSERT INTO vnetwork ("VM ID", "Network", "Type", "VLAN") VALUES
				('vm-1', 'vm_net', 'standard', '0'),
				('vm-2', 'VM Network', 'distributed', '100'),
				('vm-2', 'workload_net', 'standard', '10'),
				('vm-3', 'VM Network', 'distributed', '100'),
				('vm-4', 'Other Network', 'distributed', NULL);
		`)
		Expect(err).To(Succeed())

		applianceNetwork := inventory.Network{Name: "vm_net", Type: "standard", VlanId: "0", VmsCount: 1}
		workloadStandardNetwork := inventory.Network{Name: "workload_net", Type: "standard", VlanId: "10", VmsCount: 1}
		workloadNetwork := inventory.Network{
			Name:     "VM Network",
			Type:     "distributed",
			Dvswitch: "dvSwitch-1",
			VlanId:   "100",
			VmsCount: 2,
		}
		otherNetwork := inventory.Network{
			Name:     "Other Network",
			Type:     "distributed",
			Dvswitch: "dvSwitch-2",
			VmsCount: 1,
		}

		ctx := context.Background()
		full, err := parser.BuildInventory(ctx, nil)
		Expect(err).To(Succeed())
		Expect(full.VCenter.VMs.Total).To(Equal(2))
		Expect(full.VCenter.Infra.Networks).To(ConsistOf(applianceNetwork, workloadNetwork, workloadStandardNetwork, otherNetwork))
		Expect(full.Clusters["cluster-a"].Infra.Networks).To(ConsistOf(applianceNetwork, workloadNetwork, workloadStandardNetwork))
		Expect(full.Clusters["cluster-b"].Infra.Networks).To(ConsistOf(otherNetwork))

		groupNetwork := workloadNetwork
		groupNetwork.VmsCount = 1

		group, err := parser.BuildInventory(ctx, []string{"vm-1", "vm-2", "vm-4"})
		Expect(err).To(Succeed())
		Expect(group.VCenter.VMs.Total).To(Equal(1))
		Expect(group.VCenter.Infra.Networks).To(ConsistOf(groupNetwork, workloadStandardNetwork))
		Expect(group.Clusters["cluster-a"].Infra.Networks).To(ConsistOf(groupNetwork, workloadStandardNetwork))
		Expect(group.Clusters["cluster-b"].Infra.Networks).To(BeEmpty())
	})

	It("counts both adapters on a VM when their VLAN is unset", func() {
		parser, db, cleanup := setupTestParser(GinkgoTB(), nil)
		DeferCleanup(cleanup)

		_, err := db.Exec(`
			INSERT INTO vinfo ("VM ID", "VM") VALUES ('vm-1', 'appliance');
			INSERT INTO vnetwork ("VM ID", "Network", "Type")
			VALUES ('vm-1', 'vm_net', 'VirtualVmxnet3'), ('vm-1', 'vm_net', 'VirtualVmxnet3');
		`)
		Expect(err).To(Succeed())

		full, err := parser.BuildInventory(context.Background(), nil)
		Expect(err).To(Succeed())
		Expect(full.VCenter.Infra.Networks).To(ConsistOf(
			inventory.Network{Name: "vm_net", Type: "unsupported", VmsCount: 2},
		))
	})

	It("counts standard and distributed port groups with the same name separately", func() {
		parser, db, cleanup := setupTestParser(GinkgoTB(), nil)
		DeferCleanup(cleanup)

		_, err := db.Exec(`
			INSERT INTO vcluster ("Name", "Object ID") VALUES
				('test-cluster', 'cluster-a'),
				('workload-cluster', 'cluster-b');

			INSERT INTO vinfo ("VM ID", "VM", "Cluster", "Host") VALUES
				('vm-1', 'standard-vm', 'test-cluster', 'host-a'),
				('vm-2', 'distributed-vm', 'workload-cluster', 'host-b'),
				('vm-3', 'unresolved-vm', 'test-cluster', 'host-a');

			INSERT INTO vport ("Host", "Port Group", "Switch", "VLAN")
			VALUES ('host-a', 'VM Network', 'vSwitch0', '385');
			INSERT INTO dvport ("Object ID", "Port", "Switch", "VLAN")
			VALUES ('dvportgroup-1', 'VM Network', 'vDSwitch0', '341');
			INSERT INTO vnetwork ("VM ID", "Network", "Switch", "Type", "VLAN") VALUES
				('vm-1', 'VM Network', 'vSwitch0', 'assigned', '385'),
				('vm-1', 'VM Network', 'vSwitch0', 'assigned', '385'),
				('vm-2', 'VM Network', 'vDSwitch0', 'assigned', '341'),
				('vm-3', 'VM Network', NULL, 'assigned', NULL);
		`)
		Expect(err).To(Succeed())

		standard := inventory.Network{Name: "VM Network", Type: "standard", VlanId: "385", VmsCount: 2}
		distributed := inventory.Network{
			Name:     "VM Network",
			Type:     "distributed",
			Dvswitch: "vDSwitch0",
			VlanId:   "341",
			VmsCount: 1,
		}
		unresolved := inventory.Network{Name: "VM Network", Type: "unsupported", VmsCount: 1}

		full, err := parser.BuildInventory(context.Background(), nil)
		Expect(err).To(Succeed())
		Expect(full.VCenter.Infra.Networks).To(ConsistOf(standard, distributed, unresolved))
		Expect(full.Clusters["cluster-a"].Infra.Networks).To(ConsistOf(standard, unresolved))
		Expect(full.Clusters["cluster-b"].Infra.Networks).To(ConsistOf(distributed))
	})
})
