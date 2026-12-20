package mappers_test

import (
	"encoding/json"
	"testing"
	"time"

	model2 "github.com/kubev2v/migration-planner/internal/model"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner-common/estimations/complexity"
	"github.com/kubev2v/migration-planner-common/estimations/engines"
	"github.com/kubev2v/migration-planner-common/estimations/estimation"
	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/handlers/v1alpha1/mappers"
	"github.com/kubev2v/migration-planner/internal/service"
	servicemappers "github.com/kubev2v/migration-planner/internal/service/mappers"
	storemappers "github.com/kubev2v/migration-planner/internal/store/mappers"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/internal/util"
	"github.com/kubev2v/migration-planner/pkg/inventory"
	"github.com/kubev2v/migration-planner/pkg/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMappers(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Mappers Suite")
}

var _ = Describe("AssessmentToV2API", func() {
	DescribeTable("exposes the assessment UUID and name", func(sourceType string) {
		assessmentID := uuid.MustParse("11111111-1111-4111-8111-111111111111")
		vcenterID := "22222222-2222-4222-8222-222222222222"
		assessment := model2.Assessment{
			ID:         assessmentID,
			Name:       "test-assessment",
			SourceType: sourceType,
			MainInventory: model2.AssessmentInventory{
				ID:        uuid.MustParse("33333333-3333-4333-8333-333333333333"),
				VCenterID: vcenterID,
			},
		}
		result := mappers.AssessmentToV2API(&assessment)
		body, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		var response map[string]any
		Expect(json.Unmarshal(body, &response)).To(Succeed())
		Expect(response).To(HaveKeyWithValue("id", assessmentID.String()))
		Expect(response).To(HaveKeyWithValue("name", "test-assessment"))
		Expect(result.Data.Id).To(Equal(vcenterID))
	},
		Entry("inventory", service.SourceTypeInventory),
		Entry("agent", service.SourceTypeAgent),
		Entry("RVTools", service.SourceTypeRvtools),
	)
})

var _ = Describe("AssessmentClustersToAPI", func() {
	It("detects vSAN from VM disk types when datastore data is unavailable", func() {
		rows := mappers.AssessmentClustersToAPI("vc-1", map[string]model2.InventoryData{
			"cluster-1": {Vms: model2.VMs{
				DiskTypes: &map[string]model2.DiskTypeSummary{"vSAN": {VmCount: 1}},
			}},
		})
		Expect(rows).To(HaveLen(1))
		Expect(rows[0].Vsan).To(HaveValue(BeTrue()))
	})
})

var _ = Describe("SourceToApi", func() {
	DescribeTable("maps download status independently of agent and inventory state", func(downloaded bool, updateType string, agentStatus string, expected api.SourceOvaDownloadStatus) {
		source := model.Source{
			ImageInfra: model.ImageInfra{OVADownloaded: downloaded},
			UpdateType: updateType,
			Agents:     []model.Agent{{Status: agentStatus, Version: "v0.33.0"}},
		}
		result, err := mappers.SourceToApi(source)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.OvaDownloadStatus).To(Equal(expected))
		body, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		var response map[string]any
		Expect(json.Unmarshal(body, &response)).To(Succeed())
		Expect(response).To(HaveKeyWithValue("ovaDownloadStatus", string(expected)))
	},
		Entry("pending", false, "auto", "", api.DownloadPending),
		Entry("downloaded", true, "auto", "", api.OvaDownloaded),
		Entry("agent report does not imply a download", false, "auto", "up-to-date", api.DownloadPending),
		Entry("disconnection does not reset a download", true, "auto", "not-connected", api.OvaDownloaded),
		Entry("manual upload does not imply a download", false, "manual", "", api.DownloadPending),
		Entry("manual upload does not reset a download", true, "manual", "", api.OvaDownloaded),
	)

	It("includes download status for sources without agents in list responses", func() {
		result := mappers.SourceListToApi(model.SourceList{
			{ImageInfra: model.ImageInfra{OVADownloaded: false}},
			{ImageInfra: model.ImageInfra{OVADownloaded: true}},
		})
		Expect(result).To(HaveLen(2))
		Expect(result[0].OvaDownloadStatus).To(Equal(api.DownloadPending))
		Expect(result[1].OvaDownloadStatus).To(Equal(api.OvaDownloaded))
	})

	It("maps UpdateType when set", func() {
		source := model.Source{
			ID:         uuid.New(),
			Name:       "test-source",
			UpdateType: "auto",
		}
		result, err := mappers.SourceToApi(source)
		Expect(err).To(BeNil())
		Expect(result.UpdateType).NotTo(BeNil())
		Expect(*result.UpdateType).To(Equal(api.SourceUpdateType("auto")))
	})

	It("omits UpdateType when empty", func() {
		source := model.Source{
			ID:         uuid.New(),
			Name:       "test-source",
			UpdateType: "",
		}
		result, err := mappers.SourceToApi(source)
		Expect(err).To(BeNil())
		Expect(result.UpdateType).To(BeNil())
	})

	Describe("appliance version fields", func() {
		var savedVersion, savedMin string

		BeforeEach(func() {
			savedVersion = version.Get().AgentVersionName
			savedMin = version.MinApplianceVersion()
			version.SetAgentVersionName("v0.33.0")
			version.SetMinApplianceVersion("")
		})

		AfterEach(func() {
			version.SetAgentVersionName(savedVersion)
			version.SetMinApplianceVersion(savedMin)
		})

		It("maps the agent-reported version and the supported flag", func() {
			source := model.Source{
				Agents: []model.Agent{{Version: "v0.33.0"}},
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).To(BeNil())
			Expect(result.AgentVersion).NotTo(BeNil())
			Expect(*result.AgentVersion).To(Equal("v0.33.0"))
			Expect(result.AgentVersionWarning).To(BeNil())
			Expect(result.ApplianceUpdateSupported).NotTo(BeNil())
			Expect(*result.ApplianceUpdateSupported).To(BeTrue())
		})

		It("uses the suggested version despite a newer SaaS version and minimum", func() {
			version.SetMinApplianceVersion("v0.33.0")
			source := model.Source{
				ApplianceUpdateStatus: model.ApplianceUpdateSupported,
				Agents:                []model.Agent{{Version: "v0.31.0"}},
				SuggestedVersion:      util.ToStrPtr("v0.32.0"),
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).NotTo(HaveOccurred())
			Expect(*result.AgentVersion).To(Equal("v0.31.0"))
			Expect(*result.AgentVersionWarning).To(ContainSubstring("Version v0.32.0 is available"))
			Expect(*result.AgentVersionWarning).NotTo(ContainSubstring("v0.33.0"))
			Expect(result.ApplianceUpdateSupported).To(HaveValue(BeTrue()))

			source.Agents[0].Version = "v0.32.0"
			result, err = mappers.SourceToApi(source)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.AgentVersionWarning).To(BeNil())
		})

		It("shows a new-OVA warning when the last check found an unsupported update", func() {
			source := model.Source{
				ApplianceUpdateStatus: model.ApplianceUpdateUnsupported,
				Agents:                []model.Agent{{Version: "v0.31.0"}},
				SuggestedVersion:      util.ToStrPtr(""),
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.AgentVersionWarning).To(HaveValue(ContainSubstring("No supported in-place update")))
			Expect(result.ApplianceUpdateSupported).To(HaveValue(BeFalse()))
		})

		It("does not infer support from a newer SaaS minimum after an inconclusive check", func() {
			version.SetMinApplianceVersion("v0.34.0")
			source := model.Source{
				Agents:                []model.Agent{{Version: "v0.32.0"}},
				SuggestedVersion:      util.ToStrPtr(""),
				ApplianceUpdateStatus: model.ApplianceUpdateUnknown,
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.AgentVersionWarning).To(BeNil())
			Expect(result.ApplianceUpdateSupported).To(BeNil())
		})

		It("keeps using the suggested version if the source stops reporting", func() {
			source := model.Source{
				ApplianceUpdateStatus: model.ApplianceUpdateSupported,
				Agents:                []model.Agent{{Version: "v0.31.0", Status: "not-connected"}},
				SuggestedVersion:      util.ToStrPtr("v0.32.0"),
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).NotTo(HaveOccurred())
			Expect(*result.AgentVersionWarning).To(ContainSubstring("Version v0.32.0 is now available"))
		})

		It("maps the warning and unsupported flag below the minimum", func() {
			version.SetMinApplianceVersion("v0.33.0")
			source := model.Source{
				Agents: []model.Agent{{Version: "v0.32.0"}},
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).To(BeNil())
			Expect(*result.AgentVersion).To(Equal("v0.32.0"))
			Expect(*result.AgentVersionWarning).To(ContainSubstring("version gap is too large"))
			Expect(*result.ApplianceUpdateSupported).To(BeFalse())
		})

		It("maps the no-information warning and unsupported flag when the version is unknown", func() {
			source := model.Source{
				Agents: []model.Agent{{Version: "v0.0.0"}},
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).To(BeNil())
			Expect(result.AgentVersion).To(BeNil())
			Expect(*result.AgentVersionWarning).To(ContainSubstring("in-place updates are not supported"))
			Expect(*result.ApplianceUpdateSupported).To(BeFalse())
		})

		It("falls back to the image-infra stamp when no agent reported", func() {
			source := model.Source{
				ImageInfra: model.ImageInfra{AgentVersion: func() *string { v := "v0.32.0"; return &v }()},
			}
			result, err := mappers.SourceToApi(source)
			Expect(err).To(BeNil())
			Expect(*result.AgentVersion).To(Equal("v0.32.0"))
			Expect(*result.AgentVersionWarning).To(ContainSubstring("You previously downloaded version v0.32.0."))
		})
	})
})

var _ = Describe("MigrationComplexityResultToAPI", func() {
	It("maps complexityByDisk, complexityByOS, complexityByOSName, diskSizeRatings, osRatings", func() {
		result := model2.MigrationComplexityResult{
			ComplexityByDisk: []complexity.DiskComplexityEntry{
				{Score: 1, VMCount: 10, TotalSizeTB: 5.0},
			},
			ComplexityByOS: []complexity.OSDifficultyEntry{
				{Score: 0, VMCount: 2},
			},
			ComplexityByOSName: []complexity.OSNameEntry{
				{Name: "Red Hat Enterprise Linux 9", Score: 1, VMCount: 10},
			},
			DiskSizeRatings: map[string]complexity.Score{"0-10TB": 1},
			OSRatings:       map[string]complexity.Score{"Red Hat Enterprise Linux 9": 1},
		}

		resp := mappers.MigrationComplexityResultToAPI(result)

		Expect(resp.ComplexityByDisk).To(HaveLen(1))
		Expect(resp.ComplexityByDisk[0].Score).To(Equal(1))
		Expect(resp.ComplexityByOS).To(HaveLen(1))
		Expect(resp.ComplexityByOSName).To(HaveLen(1))
		Expect(resp.DiskSizeRatings).To(HaveKey("0-10TB"))
		Expect(resp.OsRatings).To(HaveKey("Red Hat Enterprise Linux 9"))
	})
})

var _ = Describe("MigrationEstimationResultToAPI", func() {
	It("wraps results under estimation and populates estimationContext", func() {
		results := map[engines.Schema]*estimation.Result{
			engines.SchemaNetworkBased: {
				MinTotalDuration: 2 * time.Hour,
				MaxTotalDuration: 4 * time.Hour,
			},
		}
		ctx := &model2.EstimationContext{
			Schemas:    []engines.Schema{engines.SchemaNetworkBased},
			BaseParams: []estimation.Param{{Key: "work_hours_per_day", Value: 8.0}},
		}

		resp := mappers.MigrationEstimationResultToAPI(results, ctx)

		Expect(resp.Estimation).To(HaveKey("network-based"))
		Expect(resp.EstimationContext.Schemas).NotTo(BeNil())
		Expect(*resp.EstimationContext.Schemas).To(ContainElement("network-based"))
		Expect(resp.EstimationContext.Params).NotTo(BeNil())
		Expect(*resp.EstimationContext.Params).To(HaveKey("work_hours_per_day"))
	})

	It("preserves integer-typed param values in estimationContext", func() {
		results := map[engines.Schema]*estimation.Result{
			engines.SchemaNetworkBased: {MinTotalDuration: time.Hour, MaxTotalDuration: time.Hour},
		}
		// post_migration_engineers default is int(10) — must not be silently dropped
		ctx := &model2.EstimationContext{
			Schemas: []engines.Schema{engines.SchemaNetworkBased},
			BaseParams: []estimation.Param{
				{Key: "post_migration_engineers", Value: 10}, // int
				{Key: "work_hours_per_day", Value: 8.0},      // float64
			},
		}

		resp := mappers.MigrationEstimationResultToAPI(results, ctx)

		Expect(resp.EstimationContext.Params).NotTo(BeNil())
		Expect(*resp.EstimationContext.Params).To(HaveKey("post_migration_engineers"))
		Expect(*resp.EstimationContext.Params).To(HaveKey("work_hours_per_day"))
	})
})

var _ = Describe("OsDiskEstimationResultToAPI", func() {
	It("maps complexityByOsDisk entries with estimation and estimationContext", func() {
		buckets := []complexity.OSDiskEntry{
			{Score: 1, VMCount: 20, TotalSizeTB: 4.0},
			{Score: 2, VMCount: 5, TotalSizeTB: 1.5},
		}
		estimations := map[int]map[string]*estimation.Result{
			1: {"network-based": {MinTotalDuration: 24 * time.Hour, MaxTotalDuration: 48 * time.Hour}},
		}
		ctx := &model2.EstimationContext{
			Schemas:    []engines.Schema{engines.SchemaNetworkBased},
			BaseParams: []estimation.Param{{Key: "work_hours_per_day", Value: 8.0}},
		}

		resp := mappers.OsDiskEstimationResultToAPI(buckets, estimations, ctx, complexity.ComplexityMatrix)

		Expect(resp.ComplexityByOsDisk).To(HaveLen(2))
		entry1 := resp.ComplexityByOsDisk[0]
		Expect(entry1.Score).To(Equal(1))
		Expect(entry1.VmCount).To(Equal(20))
		Expect(entry1.TotalDiskSizeTB).To(BeNumerically("==", float32(4.0)))
		Expect(entry1.Estimation).NotTo(BeNil())
		Expect(*entry1.Estimation).To(HaveKey("network-based"))

		entry2 := resp.ComplexityByOsDisk[1]
		Expect(entry2.Estimation).To(BeNil())

		Expect(resp.EstimationContext).NotTo(BeNil())
		Expect(resp.EstimationContext.Schemas).NotTo(BeNil())
		Expect(*resp.EstimationContext.Schemas).To(ContainElement("network-based"))
		Expect(resp.ComplexityMatrix).NotTo(BeEmpty())

	})
})

var _ = Describe("InventoryToV2API", func() {
	storedAt := time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC)
	collectedAt := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	vcenterVersion := "8.0.3.0"
	for _, tc := range []struct {
		id         int
		name       string
		version    uint
		raw        model2.Inventory
		created    time.Time
		apiVersion string
		collection *time.Time
	}{
		{
			id:      1,
			name:    "v2 falls back to stored timestamp",
			version: model2.InventoryVersionV2,
			raw: model2.Inventory{
				VcenterId: "vc-id",
				Vcenter: &model2.InventoryData{
					Vms: model2.VMs{
						Total: 5,
					},
				},
			},
			created: storedAt,
		},
		{
			id:      2,
			name:    "legacy inventory uses stored timestamp",
			version: model2.InventoryVersionV1,
			raw: model2.Inventory{
				VcenterId:      "vc-id",
				CollectionTime: &collectedAt,
				VcenterVersion: &vcenterVersion,
				Vcenter: &model2.InventoryData{
					Vms: model2.VMs{
						Total: 5,
					},
				},
			},
			created:    storedAt,
			apiVersion: "8.0.3.0",
			collection: &collectedAt,
		},
	} {
		It(tc.name, func() {

			data := mappers.InventoryToV2API(model2.AssessmentInventory{
				VCenterID: "vc-id", Version: tc.version, CreatedAt: storedAt, Inventory: tc.raw,
			})
			raw, err := json.Marshal(data)
			Expect(err).NotTo(HaveOccurred())
			var result api.InventoryV2
			Expect(json.Unmarshal(raw, &result)).To(Succeed())
			Expect(result.CreatedAt).To(HaveValue(BeTemporally("==", tc.created)))
			Expect(result.CollectionTime).To(Equal(tc.collection))
			Expect(result.Data.Vms.Total).To(Equal(5))
			if tc.apiVersion != "" {
				Expect(result.VcenterVersion).To(HaveValue(Equal(tc.apiVersion)))
			} else {
				Expect(result.VcenterVersion).To(BeNil())
			}
			Expect(result.Data.Infra.Datastores).NotTo(BeNil(), "inventory collections must be normalized")
			Expect(result.Data.Vms.PowerStates).NotTo(BeNil(), "inventory collections must be normalized")
		})
	}
})

var _ = Describe("AssessmentToV2API", func() {
	var assessment *model2.Assessment

	BeforeEach(func() {
		assessment = &model2.Assessment{
			SourceType: service.SourceTypeRvtools,
			MainInventory: model2.AssessmentInventory{
				Name: "combined.xlsx",
				Inventory: model2.Inventory{
					Vcenter: &model2.InventoryData{Vms: model2.VMs{Total: 30}},
				},
			},
		}
	})

	It("returns named RVTools subsets with their vCenter IDs and preserves duplicate filenames", func() {
		first, second, unnamed := "550E8400-E29B-41D4-A716-446655440000", "legacy-vcenter", "unnamed-vcenter"
		assessment.SubsetInventories = []model2.AssessmentInventory{
			{VCenterID: first, Name: "same.xlsx", IsSubset: true},
			{VCenterID: second, Name: "same.xlsx", IsSubset: true},
			{VCenterID: unnamed, IsSubset: true},
		}

		result := mappers.AssessmentToV2API(assessment)
		Expect(result.Files).NotTo(BeNil())
		Expect(*result.Files).To(ConsistOf(
			api.AssessmentRvtoolsFile{VcenterId: first, Filename: "same.xlsx"},
			api.AssessmentRvtoolsFile{VcenterId: second, Filename: "same.xlsx"},
		))
		Expect(result.Vcenters).To(ConsistOf(
			api.VCenterSummary{Id: first},
			api.VCenterSummary{Id: second},
			api.VCenterSummary{Id: unnamed},
		))
		Expect(result.Data.Data.Vms.Total).To(Equal(30))
	})

	DescribeTable("serializes empty files as an array", func(sourceType string, subsets []model2.AssessmentInventory) {
		assessment.SourceType = sourceType
		assessment.SubsetInventories = subsets

		result := mappers.AssessmentToV2API(assessment)
		Expect(result.Files).NotTo(BeNil())
		Expect(*result.Files).To(BeEmpty())
		encoded, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		var fields map[string]json.RawMessage
		Expect(json.Unmarshal(encoded, &fields)).To(Succeed())
		Expect(string(fields["files"])).To(Equal("[]"))
	},
		Entry("no RVTools subsets", service.SourceTypeRvtools, nil),
		Entry("RVTools without saved filenames", service.SourceTypeRvtools, []model2.AssessmentInventory{
			{VCenterID: uuid.NewString(), IsSubset: true},
		}),
		Entry("agent assessment", service.SourceTypeAgent, []model2.AssessmentInventory{
			{VCenterID: uuid.NewString(), Name: "agent-label", IsSubset: true},
		}),
		Entry("manual assessment", service.SourceTypeInventory, []model2.AssessmentInventory{
			{VCenterID: uuid.NewString(), Name: "manual-label", IsSubset: true},
		}),
	)
})

var _ = Describe("Inventory collection time", func() {
	It("preserves source, subset, and assessment collection times in API responses", func() {
		raw := []byte(`{"vcenter_id":"vc-1","clusters":{},"collection_time":"2026-09-20T10:30:00Z"}`)
		want := time.Date(2026, 9, 20, 10, 30, 0, 0, time.UTC)
		var input api.Inventory
		Expect(json.Unmarshal(raw, &input)).To(Succeed())
		domain := mappers.InventoryFromAPI(input)
		Expect(domain.CollectionTime).To(Equal(&want))
		Expect(mappers.InventoryToAPI(domain).CollectionTime).To(Equal(&want))
		source, err := mappers.SourceToApi(model.Source{Inventory: raw})
		Expect(err).NotTo(HaveOccurred())
		Expect(source.Inventory.CollectionTime).To(Equal(&want))
		subset, err := mappers.SourceInventoryToApi(model.SourceSubsetInventory{Inventory: raw})
		Expect(err).NotTo(HaveOccurred())
		Expect(subset.Inventory.CollectionTime).To(Equal(&want))
		assessmentID := uuid.New()
		storedAt := want.Add(12 * time.Hour)
		main := model.AssessmentInventory{
			AssessmentID: assessmentID,
			ID:           uuid.New(),
			CreatedAt:    storedAt,
			Name:         "main",
			Inventory:    raw,
			IsSubset:     false,
			Version:      model.InventoryVersionV2,
		}

		group := model.AssessmentInventory{
			AssessmentID: assessmentID,
			ID:           uuid.New(),
			CreatedAt:    storedAt,
			Name:         "group",
			Inventory:    raw,
			IsSubset:     true,
			Version:      model.InventoryVersionV2,
		}
		createdAt := want.Add(24 * time.Hour)
		domainAssessment, err := storemappers.AssessmentFromStore(&model.Assessment{
			CreatedAt:   createdAt,
			Inventories: []model.AssessmentInventory{main, group},
		})
		Expect(err).NotTo(HaveOccurred())
		assessmentApi := mappers.AssessmentToV2API(&domainAssessment)
		Expect(assessmentApi.Data.CreatedAt).To(HaveValue(BeTemporally("==", storedAt)))
		Expect(assessmentApi.Data.CollectionTime).To(Equal(&want))
		Expect(domainAssessment.SubsetInventories).To(HaveLen(1))
		groupAPI := mappers.InventoryToV2API(domainAssessment.SubsetInventories[0])
		Expect(groupAPI.CollectionTime).To(Equal(&want))
	})
})

var _ = Describe("Inventory datastore storage metadata", func() {
	It("preserves metadata through the service model and persisted inventory", func() {
		backingIDs := []string{"naa.123", "naa.456"}
		filesystem := "VMFS"
		version := int32(6)
		datastore := api.Datastore{
			DiskId:                 "datastore-1",
			BackingDeviceIds:       &backingIDs,
			FilesystemType:         &filesystem,
			FilesystemMajorVersion: &version,
		}
		input := api.Inventory{
			Vcenter: &api.InventoryData{Infra: api.Infra{Datastores: []api.Datastore{datastore}}},
			Clusters: map[string]api.InventoryData{
				"cluster-1": {Infra: api.Infra{Datastores: []api.Datastore{datastore}}},
			},
		}
		domain := mappers.InventoryFromAPI(input)
		data, err := json.Marshal(domain)
		Expect(err).NotTo(HaveOccurred())
		var restored model2.Inventory
		Expect(json.Unmarshal(data, &restored)).To(Succeed())
		output := mappers.InventoryToAPI(restored)
		Expect(output.Vcenter.Infra.Datastores).To(Equal(input.Vcenter.Infra.Datastores))
		Expect(output.Clusters["cluster-1"].Infra.Datastores).To(Equal(input.Clusters["cluster-1"].Infra.Datastores))
	})
})

var _ = Describe("Storage array API mapping", func() {
	It("exposes canonical identity through service and API mappings at both scopes", func() {
		data := inventory.InventoryData{Infra: inventory.InfraData{Datastores: []inventory.Datastore{{
			DiskId: "vvol", Vendor: "LUN vendor", Model: "LUN model", BackingDeviceIDs: []string{"naa.device"},
			StorageArrays:      []inventory.StorageArray{{UUID: "array-1", Name: "array", VendorID: "vendor", ModelID: "model"}, {Name: "partial"}},
			StorageContainerID: "container-1",
		}}}}
		domain := servicemappers.InventoryFromDuckDB(&inventory.Inventory{VCenter: &data, Clusters: map[string]inventory.InventoryData{"cluster": data}})
		result := mappers.InventoryToAPI(*domain)
		for _, datastore := range []api.Datastore{result.Vcenter.Infra.Datastores[0], result.Clusters["cluster"].Infra.Datastores[0]} {
			encoded, err := json.Marshal(datastore)
			Expect(err).NotTo(HaveOccurred())
			var wire map[string]any
			Expect(json.Unmarshal(encoded, &wire)).To(Succeed())
			Expect(wire["storageArrays"]).To(Equal([]any{
				map[string]any{"uuid": "array-1", "name": "array", "vendorId": "vendor", "modelId": "model"},
				map[string]any{"name": "partial"},
			}))
			Expect(wire["storageContainerId"]).To(Equal("container-1"))
			Expect(wire["vendor"]).To(Equal("LUN vendor"))
			Expect(wire["backingDeviceIds"]).To(Equal([]any{"naa.device"}))
		}
	})

	DescribeTable("retains uploaded identity through persisted service inventory", func(datastore string, known bool) {
		raw := []byte(`{"vcenter_id":"vc","vcenter":{"infra":{"datastores":[` + datastore + `]}},"clusters":{"cluster":{"infra":{"datastores":[` + datastore + `]}}}}`)
		var input api.Inventory
		Expect(json.Unmarshal(raw, &input)).To(Succeed())
		domain := mappers.InventoryFromAPI(input)
		encoded, err := json.Marshal(domain)
		Expect(err).NotTo(HaveOccurred())
		var restored model2.Inventory
		Expect(json.Unmarshal(encoded, &restored)).To(Succeed())
		result := mappers.InventoryToAPI(restored)
		for _, datastore := range []api.Datastore{result.Vcenter.Infra.Datastores[0], result.Clusters["cluster"].Infra.Datastores[0]} {
			encoded, err := json.Marshal(datastore)
			Expect(err).NotTo(HaveOccurred())
			var wire map[string]any
			Expect(json.Unmarshal(encoded, &wire)).To(Succeed())
			if known {
				Expect(wire["storageArrays"]).To(Equal([]any{
					map[string]any{"uuid": "array-1", "name": "Main", "vendorId": "vendor", "modelId": "model"},
					map[string]any{"name": "partial"},
				}))
				Expect(wire["storageContainerId"]).To(Equal("container"))
			} else {
				Expect(wire).NotTo(HaveKey("storageArrays"))
				Expect(wire).NotTo(HaveKey("storageContainerId"))
			}
		}
	},
		Entry("source records including partial identity", `{"diskId":"vvol","storageArrays":[{"uuid":"array-1","name":"Main","vendorId":"vendor","modelId":"model"},{"name":"partial"}],"storageContainerId":"container"}`, true),
		Entry("historical payload", `{"diskId":"legacy"}`, false),
	)
})

var _ = Describe("Inventory host details and storage metadata", func() {
	DescribeTable("preserves hosts through service mapping and persisted assessment inventory", func(hostJSON string) {
		raw := []byte(`{"vcenter_id":"vc1","vcenter":{"infra":{"hosts":[` + hostJSON + `]}},"clusters":{"cluster1":{"infra":{"hosts":[` + hostJSON + `]}}}}`)
		var input api.Inventory
		Expect(json.Unmarshal(raw, &input)).To(Succeed())
		domain := mappers.InventoryFromAPI(input)
		mapped, err := json.Marshal(domain)
		Expect(err).NotTo(HaveOccurred())
		// Assessments are also loaded directly from raw collection JSON.
		for _, data := range [][]byte{mapped, raw} {
			var restored model2.Inventory
			Expect(json.Unmarshal(data, &restored)).To(Succeed())
			output := mappers.InventoryToAPI(restored)
			Expect(output.Vcenter.Infra.Hosts).To(Equal(input.Vcenter.Infra.Hosts))
			Expect(output.Clusters["cluster1"].Infra.Hosts).To(Equal(input.Clusters["cluster1"].Infra.Hosts))
		}
	},
		Entry("all fields and orphan LUNs", `{"id":"host1","datacenter":"dc-1","cluster":"cluster-1","vendor":"host vendor","model":"host model","cpuModel":"Xeon Gold","serialNumber":"SN-1","storageAdapters":[{"device":"vmhba1","key":"hba1","type":"FC","protocol":"FibreChannel","model":"adapter model","driver":"driver","nodeWwn":"000123","portWwn":"000456"}],"storageLuns":[{"canonicalName":"naa.001","key":"lun1","lunUuid":"000uuid","vendor":"LUN vendor","model":"LUN model","adapterDevices":["vmhba1","vmhba2"]},{"canonicalName":"naa.orphan"}]}`),
		Entry("reported path count without path details", `{"id":"host1","storageLuns":[{"key":"lun1","multipath":{"reportedPathCount":4}}]}`),
		Entry("explicit zero path count without path details", `{"id":"host1","storageLuns":[{"key":"lun1","multipath":{"reportedPathCount":0}}]}`),
		Entry("historical inventory without storage", `{"id":"host1","vendor":"vendor","model":"model"}`),
	)
})

var _ = DescribeTable("Inventory OS MTV status preserves through the service model and persisted inventory",
	func(status *api.OsInfoMtvStatus) {
		osInfo := map[string]api.OsInfo{"guest": {Count: 1, Supported: true, MtvStatus: status}}
		input := api.Inventory{Vcenter: &api.InventoryData{Vms: api.VMs{OsInfo: &osInfo}}}
		data, err := json.Marshal(mappers.InventoryFromAPI(input))
		Expect(err).NotTo(HaveOccurred())
		var restored model2.Inventory
		Expect(json.Unmarshal(data, &restored)).To(Succeed())
		output := mappers.InventoryToAPI(restored)
		Expect((*output.Vcenter.Vms.OsInfo)["guest"].MtvStatus).To(Equal(status))
	},
	Entry("unreported", nil),
	Entry("green", util.Ptr(api.Green)),
	Entry("blue", util.Ptr(api.Blue)),
)

var _ = Describe("Host multipath inventory persistence", func() {
	It("round-trips scoped paths and NVMe controllers through assessment inventory", func() {
		const input = `{"vcenter_id":"vc-1","vcenter":{"infra":{"hosts":[{
			"id":"host-1","vcenterId":"vc-1","vendor":"","model":"",
			"storageLuns":[{"key":"scsi-1","multipath":{"logicalUnitKey":"lu-1","reportedPathCount":99,"paths":[
				{"key":"path-1","adapterKey":"hba-1","state":"active","isWorkingPath":false},
				{"key":"path-2","adapterKey":"hba-1","state":"standby"}
			]}}],
			"nvmeTopology":[{"key":"interface-1","connectedControllers":[{"key":"controller-1","transportType":"tcp","namespaces":[{"id":1}]}]}]
		}]}}}`
		var received api.Inventory
		Expect(json.Unmarshal([]byte(input), &received)).To(Succeed())

		persisted, err := json.Marshal(mappers.InventoryFromAPI(received))
		Expect(err).NotTo(HaveOccurred())
		var restored model2.Inventory
		Expect(json.Unmarshal(persisted, &restored)).To(Succeed())
		result, err := json.Marshal(mappers.InventoryToAPI(restored))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(result)).To(ContainSubstring(`"vcenterId":"vc-1"`))
		Expect(string(result)).To(ContainSubstring(`"reportedPathCount":2`))
		Expect(string(result)).To(ContainSubstring(`"isWorkingPath":false`))
		Expect(string(result)).To(ContainSubstring(`"transportType":"tcp"`))
	})
})
