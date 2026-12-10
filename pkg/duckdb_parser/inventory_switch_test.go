package duckdb_parser

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kubev2v/migration-planner/pkg/inventory"
)

var _ = Describe("Inventory switch details", func() {
	It("preserves network rows and attachment counts across inventory scopes", func() {
		parser, db, cleanup := setupTestParser(GinkgoTB(), nil)
		DeferCleanup(cleanup)

		_, err := db.Exec(`
			INSERT INTO vcluster ("Name", "Object ID") VALUES ('cluster', 'cluster-1');
			INSERT INTO vinfo ("VM ID", "VM", "Cluster", "Host") VALUES
				('vm-1', 'one', 'cluster', 'host-a'),
				('vm-2', 'two', 'cluster', 'host-b');
			INSERT INTO vswitch ("Host", "Switch", "Key", "MTU") VALUES
				('host-a', 'standard-a', 'a', 1500),
				('host-b', 'standard-b', 'b', 9000);
			INSERT INTO vport ("Host", "Port Group", "Switch") VALUES
				('host-a', 'Management', 'standard-a'),
				('host-b', 'Management', 'standard-b');
			INSERT INTO dvswitch ("Switch", "Object ID", "Max MTU") VALUES
				('distributed-a', 'dvs-1', NULL),
				('shared-name', 'dvs-2', 1500),
				('shared-name', 'dvs-3', 1500);
			INSERT INTO dvport ("Port", "Object ID", "Switch", "Switch ID") VALUES
				('Storage', 'group-1', 'distributed-a', 'dvs-1'),
				('Ambiguous', 'group-2', 'shared-name', 'dvs-2'),
				('Ambiguous', 'group-2', 'shared-name', 'dvs-3');
			INSERT INTO vnetwork ("VM ID", "Network", "Port Group Type", "Switch", "VLAN") VALUES
				('vm-1', 'Management', 'standard', 'standard-a', '10'),
				('vm-1', 'Management', 'standard', 'standard-a', '10'),
				('vm-2', 'Management', 'standard', 'standard-b', '20'),
				('vm-2', 'Storage', 'distributed', 'distributed-a', '30'),
				('vm-1', 'Ambiguous', 'distributed', 'dvs-2', '40'),
				('vm-2', 'Ambiguous', 'distributed', 'dvs-3', '40'),
				('vm-1', 'Unresolved', 'distributed', 'reported-name', '50');
		`)
		Expect(err).To(Succeed())

		mtuA, mtuB := int32(1500), int32(9000)
		managementA := inventory.Network{
			Name: "Management", Type: "standard", VlanId: "10", VmsCount: 2,
			Switch: &inventory.NetworkSwitch{Name: "standard-a", Type: "standard", MTU: &mtuA},
		}
		managementB := inventory.Network{
			Name: "Management", Type: "standard", VlanId: "20", VmsCount: 1,
			Switch: &inventory.NetworkSwitch{Name: "standard-b", Type: "standard", MTU: &mtuB},
		}
		storage := inventory.Network{
			Name: "Storage", Type: "distributed", VlanId: "30", VmsCount: 1,
			Switch: &inventory.NetworkSwitch{Name: "distributed-a", Type: "distributed"},
		}
		ambiguous := inventory.Network{
			Name: "Ambiguous", Type: "distributed", VlanId: "40", VmsCount: 2,
		}
		unresolved := inventory.Network{
			Name: "Unresolved", Type: "distributed", VlanId: "50", VmsCount: 1,
		}

		ctx := context.Background()
		full, err := parser.BuildInventory(ctx, nil)
		Expect(err).To(Succeed())
		Expect(full.VCenter.Infra.Networks).To(ConsistOf(managementA, managementB, storage, ambiguous, unresolved))
		Expect(full.Clusters["cluster-1"].Infra.Networks).To(ConsistOf(managementA, managementB, storage, ambiguous, unresolved))

		scoped, err := parser.BuildInventory(ctx, []string{"vm-1"})
		Expect(err).To(Succeed())
		ambiguous.VmsCount = 1
		ambiguous.Switch = &inventory.NetworkSwitch{Name: "shared-name", Type: "distributed", MTU: &mtuA}
		Expect(scoped.VCenter.Infra.Networks).To(ConsistOf(managementA, ambiguous, unresolved))
		Expect(scoped.Clusters["cluster-1"].Infra.Networks).To(ConsistOf(managementA, ambiguous, unresolved))
	})
})
