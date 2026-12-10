package mappers_test

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/handlers/v1alpha1/mappers"
	"github.com/kubev2v/migration-planner/internal/model"
	servicemappers "github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/pkg/inventory"
)

var _ = Describe("Inventory switch responses", func() {
	It("maps collected network fields and includes distributed names in assessment events", func() {
		networkSwitch := &inventory.NetworkSwitch{Name: "dvSwitch1", Type: "distributed"}
		parsed := inventory.Inventory{
			VCenter: &inventory.InventoryData{Infra: inventory.InfraData{
				Networks: []inventory.Network{
					{
						Name:     "VM Network",
						Type:     "dvportgroup",
						Switch:   networkSwitch,
						VlanId:   "100",
						VmsCount: 25,
					},
					{Name: "Management Network", Type: "standard"},
				},
			}},
		}

		domain := servicemappers.InventoryFromDuckDB(&parsed)
		networks := domain.Vcenter.Infra.Networks
		Expect(networks).To(HaveLen(2))
		Expect(networks[0].Name).To(Equal("VM Network"))
		Expect(networks[0].Type).To(Equal(model.NetworkType("dvportgroup")))
		Expect(networks[0].Switch).To(Equal(networkSwitch))
		Expect(networks[0].VlanId).To(HaveValue(Equal("100")))
		Expect(networks[0].VmsCount).To(HaveValue(Equal(25)))
		Expect(networks[1]).To(Equal(model.Network{Name: "Management Network", Type: "standard"}))

		event := servicemappers.ToStreamerModel(*domain)
		Expect(event.Data.Infra.Networks).To(HaveLen(2))
		Expect(event.Data.Infra.Networks[0].Dvswitch).To(Equal("dvSwitch1"))
		Expect(event.Data.Infra.Networks[1].Dvswitch).To(BeEmpty())
	})

	It("loads older saved networks with the retired switch field", func() {
		raw := []byte(`{
			"vcenter": {"infra": {"networks": [
				{"name": "Storage", "type": "distributed", "dvswitch": "dvs-legacy"}
			]}},
			"clusters": {"cluster-1": {"infra": {"networks": [
				{"name": "Storage", "type": "distributed", "dvswitch": "dvs-legacy"}
			]}}}
		}`)
		var saved model.Inventory
		Expect(json.Unmarshal(raw, &saved)).To(Succeed())

		result := mappers.InventoryToAPI(saved)
		Expect(result.Vcenter.Infra.Networks).To(HaveLen(1))
		scoped := mappers.ClusterInventoryToAPI(saved.Clusters["cluster-1"])
		Expect(scoped.Infra.Networks).To(Equal(result.Vcenter.Infra.Networks))
		encoded, err := json.Marshal(scoped.Infra.Networks[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(encoded).To(MatchJSON(`{"name":"Storage","type":"distributed"}`))
	})

	It("preserves resolved switches and omits unresolved switches through storage", func() {
		raw := []byte(`{
			"vcenter": {"infra": {"networks": [
				{"name": "Storage", "type": "distributed", "dvswitch": "reported-name"},
				{"name": "Management", "type": "standard", "switch": {"name":"vSwitch0","type":"standard","mtu":null}}
			]}}
		}`)
		var incoming api.Inventory
		Expect(json.Unmarshal(raw, &incoming)).To(Succeed())

		persisted, err := json.Marshal(mappers.InventoryFromAPI(incoming))
		Expect(err).NotTo(HaveOccurred())
		var saved model.Inventory
		Expect(json.Unmarshal(persisted, &saved)).To(Succeed())
		result := mappers.InventoryToAPI(saved)
		Expect(result.Vcenter.Infra.Networks).To(Equal(incoming.Vcenter.Infra.Networks))

		encoded, err := json.Marshal(result.Vcenter.Infra.Networks[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(encoded).To(MatchJSON(`{"name":"Storage","type":"distributed"}`))

		encoded, err = json.Marshal(result.Vcenter.Infra.Networks[1].Switch)
		Expect(err).NotTo(HaveOccurred())
		Expect(encoded).To(MatchJSON(`{"name":"vSwitch0","type":"standard","mtu":null}`))
	})
})
