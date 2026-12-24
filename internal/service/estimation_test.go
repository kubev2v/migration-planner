package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner-common/estimations/engines"
	"github.com/kubev2v/migration-planner-common/estimations/estimation"
	svcmodel "github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/eventwrap"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func countOutboxEventsByType(outboxEvents []model.OutboxEvent, eventType string) int {
	count := 0
	for _, e := range outboxEvents {
		if e.EventType == eventType {
			count++
		}
	}
	return count
}

// helpers for complexity tests

func buildOsInfo(entries map[string]int) *map[string]svcmodel.OsInfo {
	m := make(map[string]svcmodel.OsInfo, len(entries))
	for name, count := range entries {
		m[name] = svcmodel.OsInfo{Count: count}
	}
	return &m
}

func buildDiskSizeTier(entries map[string]svcmodel.DiskSizeTierSummary) *map[string]svcmodel.DiskSizeTierSummary {
	return &entries
}

func createTestInventoryForComplexity(clusterID string, osInfo *map[string]svcmodel.OsInfo, diskSizeTier *map[string]svcmodel.DiskSizeTierSummary) []byte {
	diskComplexityTier := map[string]svcmodel.DiskSizeTierSummary{
		"0-10TiB": {VmCount: 125, TotalSizeTB: 8.5},
	}
	inventory := svcmodel.Inventory{
		Clusters: map[string]svcmodel.InventoryData{
			clusterID: {
				Vms: svcmodel.VMs{
					Total:              10,
					OsInfo:             osInfo,
					DiskSizeTier:       diskSizeTier,
					DiskComplexityTier: &diskComplexityTier,
					DiskGB:             svcmodel.VMResourceBreakdown{Total: 100},
					CpuCores:           svcmodel.VMResourceBreakdown{Total: 40},
					RamGB:              svcmodel.VMResourceBreakdown{Total: 80},
				},
			},
		},
	}
	data, err := json.Marshal(inventory)
	Expect(err).ToNot(HaveOccurred())
	return data
}

func buildComplexityDistribution(entries map[string]svcmodel.DiskSizeTierSummary) *map[string]svcmodel.DiskSizeTierSummary {
	return &entries
}

func createTestInventoryWithComplexityDistribution(
	clusterID string,
	osInfo *map[string]svcmodel.OsInfo,
	diskSizeTier *map[string]svcmodel.DiskSizeTierSummary,
	dist *map[string]svcmodel.DiskSizeTierSummary,
) []byte {
	inventory := svcmodel.Inventory{
		Clusters: map[string]svcmodel.InventoryData{
			clusterID: {
				Vms: svcmodel.VMs{
					Total:                  10,
					OsInfo:                 osInfo,
					DiskSizeTier:           diskSizeTier,
					ComplexityDistribution: dist,
					DiskGB:                 svcmodel.VMResourceBreakdown{Total: 100},
					CpuCores:               svcmodel.VMResourceBreakdown{Total: 40},
					RamGB:                  svcmodel.VMResourceBreakdown{Total: 80},
				},
			},
		},
	}
	data, err := json.Marshal(inventory)
	Expect(err).ToNot(HaveOccurred())
	return data
}

func createTestAssessmentWithComplexityDistribution(
	id uuid.UUID,
	username, orgID, clusterID string,
	osInfo *map[string]svcmodel.OsInfo,
	diskSizeTier *map[string]svcmodel.DiskSizeTierSummary,
	dist *map[string]svcmodel.DiskSizeTierSummary,
) *model.Assessment {
	return &model.Assessment{
		ID:       id,
		Name:     "test-assessment",
		OrgID:    orgID,
		Username: username,
		Inventories: []model.AssessmentInventory{
			{
				ID:           uuid.New(),
				CreatedAt:    time.Now(),
				Inventory:    createTestInventoryWithComplexityDistribution(clusterID, osInfo, diskSizeTier, dist),
				AssessmentID: id,
				Version:      2,
			},
		},
	}
}

func createTestAssessmentForComplexity(id uuid.UUID, username, orgID, clusterID string, osInfo *map[string]svcmodel.OsInfo, diskSizeTier *map[string]svcmodel.DiskSizeTierSummary) *model.Assessment {
	return &model.Assessment{
		ID:       id,
		Name:     "test-assessment",
		OrgID:    orgID,
		Username: username,
		Inventories: []model.AssessmentInventory{
			{
				ID:           uuid.New(),
				CreatedAt:    time.Now(),
				Inventory:    createTestInventoryForComplexity(clusterID, osInfo, diskSizeTier),
				AssessmentID: id,
				Version:      2,
			},
		},
	}
}

func createTestAssessmentFromRawInventory(id uuid.UUID, username, orgID string, inventory []byte) *model.Assessment {
	return &model.Assessment{
		ID:       id,
		Name:     "test-assessment",
		OrgID:    orgID,
		Username: username,
		Inventories: []model.AssessmentInventory{
			{
				ID:           uuid.New(),
				CreatedAt:    time.Now(),
				Inventory:    inventory,
				AssessmentID: id,
				Version:      2,
			},
		},
	}
}

func createTestInventoryWithVcenter(osInfo *map[string]svcmodel.OsInfo, diskComplexityTier *map[string]svcmodel.DiskSizeTierSummary, dist *map[string]svcmodel.DiskSizeTierSummary) []byte {
	vcenterData := svcmodel.InventoryData{
		Vms: svcmodel.VMs{
			Total:                  10,
			OsInfo:                 osInfo,
			DiskComplexityTier:     diskComplexityTier,
			ComplexityDistribution: dist,
			DiskGB:                 svcmodel.VMResourceBreakdown{Total: 100},
			CpuCores:               svcmodel.VMResourceBreakdown{Total: 40},
			RamGB:                  svcmodel.VMResourceBreakdown{Total: 80},
		},
	}
	inventory := svcmodel.Inventory{
		Vcenter:  &vcenterData,
		Clusters: map[string]svcmodel.InventoryData{},
	}
	data, err := json.Marshal(inventory)
	Expect(err).ToNot(HaveOccurred())
	return data
}

func createTestInventoryForEstimation(clusterID string, totalVMs, totalDiskGB int) []byte {
	inventory := svcmodel.Inventory{
		Clusters: map[string]svcmodel.InventoryData{
			clusterID: {
				Vms: svcmodel.VMs{
					Total: totalVMs,
					DiskGB: svcmodel.VMResourceBreakdown{
						Total: totalDiskGB,
					},
					CpuCores: svcmodel.VMResourceBreakdown{
						Total: 40,
					},
					RamGB: svcmodel.VMResourceBreakdown{
						Total: 80,
					},
				},
			},
		},
	}
	data, err := json.Marshal(inventory)
	Expect(err).ToNot(HaveOccurred())
	return data
}

func createTestAssessmentForEstimation(id uuid.UUID, username, orgID, clusterID string, totalVMs, totalDiskGB int) *model.Assessment {
	return &model.Assessment{
		ID:       id,
		Name:     "test-assessment",
		OrgID:    orgID,
		Username: username,
		Inventories: []model.AssessmentInventory{
			{
				ID:           uuid.New(),
				CreatedAt:    time.Now(),
				Inventory:    createTestInventoryForEstimation(clusterID, totalVMs, totalDiskGB),
				AssessmentID: id,
				Version:      2,
			},
		},
	}
}

var _ = Describe("EstimationService", func() {
	var (
		mockStore     *MockStore
		estimationSrv service.EstimationServicer
		ctx           context.Context
		assessmentID  uuid.UUID
		clusterID     string
		testUsername  string
		testOrgID     string
	)

	BeforeEach(func() {
		mockStore = NewMockStore()
		inner := service.NewEstimationService(mockStore)
		estimationSrv = eventwrap.NewEventEstimationService(inner, mockStore)
		ctx = context.Background()
		assessmentID = uuid.New()
		clusterID = "cluster-test-123"
		testUsername = "test-user"
		testOrgID = "test-org"
	})

	Describe("CalculateMigrationComplexity", func() {
		var defaultOsInfo *map[string]svcmodel.OsInfo
		var defaultDiskTier *map[string]svcmodel.DiskSizeTierSummary

		BeforeEach(func() {
			defaultOsInfo = buildOsInfo(map[string]int{
				"Red Hat Enterprise Linux 9 (64-bit)": 100,
				"CentOS 7 (64-bit)":                   20,
				"FreeBSD (64-bit)":                    5,
			})
			defaultDiskTier = buildDiskSizeTier(map[string]svcmodel.DiskSizeTierSummary{
				"0-100GiB": {VmCount: 125, TotalSizeTB: 8.5},
			})
		})

		Context("successful calculation", func() {
			It("returns a result with 6 OS entries and 4 disk entries", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				Expect(result).NotTo(BeNil())
				Expect(result.ComplexityByOS).To(HaveLen(6))
				Expect(result.ComplexityByDisk).To(HaveLen(4))

				outboxCount := countOutboxEventsByType(mockStore.outboxEvents, eventwrap.EventTypeKafka)
				Expect(outboxCount).To(Equal(1))
			})

			It("places OS names into the correct score buckets", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				// score 0: no unknown entries
				Expect(result.ComplexityByOS[0].Score).To(Equal(0))
				Expect(result.ComplexityByOS[0].VMCount).To(Equal(0))
				// score 1: Red Hat (100 VMs) + CentOS 7 (20 VMs)
				Expect(result.ComplexityByOS[1].Score).To(Equal(1))
				Expect(result.ComplexityByOS[1].VMCount).To(Equal(120))
				// score 2: no medium entries
				Expect(result.ComplexityByOS[2].Score).To(Equal(2))
				Expect(result.ComplexityByOS[2].VMCount).To(Equal(0))
				// score 3: FreeBSD (5 VMs)
				Expect(result.ComplexityByOS[3].Score).To(Equal(3))
				Expect(result.ComplexityByOS[3].VMCount).To(Equal(5))
			})

			It("maps disk tier labels to correct scores with correct size values", func() {
				diskTier := buildDiskSizeTier(map[string]svcmodel.DiskSizeTierSummary{
					"0-100GiB":    {VmCount: 80, TotalSizeTB: 5.0},
					"100-500GiB":  {VmCount: 10, TotalSizeTB: 15.0},
					"500GiB-1TiB": {VmCount: 5, TotalSizeTB: 30.0},
					"1-2TiB":      {VmCount: 1, TotalSizeTB: 75.0},
				})
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, diskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				// DiskComplexityTier is set by createTestInventoryForComplexity with a fixed
				// single entry: "0-10TiB" → score 1, VmCount 125, TotalSizeTB 8.5
				Expect(err).To(BeNil())
				Expect(result.ComplexityByDisk[0].Score).To(Equal(1))
				Expect(result.ComplexityByDisk[0].VMCount).To(Equal(125))
				Expect(result.ComplexityByDisk[0].TotalSizeTB).To(Equal(8.5))
				Expect(result.ComplexityByDisk[3].Score).To(Equal(4))
				Expect(result.ComplexityByDisk[3].VMCount).To(Equal(0))
				Expect(result.ComplexityByDisk[3].TotalSizeTB).To(Equal(0.0))
			})

			It("OS entries are always in canonical score order", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				for i, score := range []int{0, 1, 2, 3, 4, -1} {
					Expect(result.ComplexityByOS[i].Score).To(Equal(score))
				}
			})

			It("disk entries are always in canonical score order 1 through 4", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				for i, entry := range result.ComplexityByDisk {
					Expect(entry.Score).To(Equal(i + 1))
				}
			})
		})

		Context("ComplexityByOSName field", func() {
			It("has one entry per distinct OS name in the inventory", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				// defaultOsInfo has 3 distinct OS names
				Expect(result.ComplexityByOSName).To(HaveLen(3))
			})

			It("assigns correct scores to each OS name", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				byName := map[string]int{}
				for _, e := range result.ComplexityByOSName {
					byName[e.Name] = e.Score
				}
				Expect(byName["Red Hat Enterprise Linux 9 (64-bit)"]).To(Equal(1))
				Expect(byName["CentOS 7 (64-bit)"]).To(Equal(1))
				Expect(byName["FreeBSD (64-bit)"]).To(Equal(3))
			})

			It("preserves VM counts from the inventory", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				byName := map[string]int{}
				for _, e := range result.ComplexityByOSName {
					byName[e.Name] = e.VMCount
				}
				Expect(byName["Red Hat Enterprise Linux 9 (64-bit)"]).To(Equal(100))
				Expect(byName["CentOS 7 (64-bit)"]).To(Equal(20))
				Expect(byName["FreeBSD (64-bit)"]).To(Equal(5))
			})

		})

		Context("assumptions fields", func() {
			It("diskSizeRatings contains exactly the 4 range keys with correct scores", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				Expect(result.DiskSizeRatings).To(HaveLen(4))
				Expect(result.DiskSizeRatings["0-10TiB"]).To(Equal(1))
				Expect(result.DiskSizeRatings["10-20TiB"]).To(Equal(2))
				Expect(result.DiskSizeRatings["20-50TiB"]).To(Equal(3))
				Expect(result.DiskSizeRatings["50+TiB"]).To(Equal(4))
			})

			It("osRatings contains one entry per distinct OS name from the inventory", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(err).To(BeNil())
				// defaultOsInfo has 3 distinct OS names
				Expect(result.OSRatings).To(HaveLen(3))
				Expect(result.OSRatings["Red Hat Enterprise Linux 9 (64-bit)"]).To(Equal(1))
				Expect(result.OSRatings["CentOS 7 (64-bit)"]).To(Equal(1))
				Expect(result.OSRatings["FreeBSD (64-bit)"]).To(Equal(3))
			})

			It("falls back to DiskSizeTier when DiskComplexityTier is absent (old snapshot)", func() {
				// Build inventory with only the old-style DiskSizeTier (no DiskComplexityTier)
				oldStyleTier := buildDiskSizeTier(map[string]svcmodel.DiskSizeTierSummary{
					"Easy (0-10TB)": {VmCount: 50, TotalSizeTB: 3.0},
				})
				oldInventory := createTestInventoryForComplexity(clusterID, defaultOsInfo, oldStyleTier)
				// Override: strip out DiskComplexityTier to simulate old snapshot
				var inv svcmodel.Inventory
				Expect(json.Unmarshal(oldInventory, &inv)).To(Succeed())
				inv.Clusters[clusterID] = svcmodel.InventoryData{
					Vms: svcmodel.VMs{
						Total:        10,
						OsInfo:       defaultOsInfo,
						DiskSizeTier: oldStyleTier,
						// DiskComplexityTier intentionally absent (nil)
						DiskGB:   svcmodel.VMResourceBreakdown{Total: 100},
						CpuCores: svcmodel.VMResourceBreakdown{Total: 40},
						RamGB:    svcmodel.VMResourceBreakdown{Total: 80},
					},
				}
				data, err := json.Marshal(inv)
				Expect(err).ToNot(HaveOccurred())
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(assessmentID, testUsername, testOrgID, data)
				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})
				Expect(err).To(BeNil())
				Expect(result.ComplexityByDisk).To(HaveLen(4))
				// "Easy (0-10TB)" maps to score 1 — verify VmCount and TotalSizeTB flowed through
				Expect(result.ComplexityByDisk[0].Score).To(Equal(1))
				Expect(result.ComplexityByDisk[0].VMCount).To(Equal(50))
				Expect(result.ComplexityByDisk[0].TotalSizeTB).To(Equal(3.0))
			})
		})

		Context("assessment not found", func() {
			It("returns ErrResourceNotFound when assessment does not exist", func() {
				result, err := estimationSrv.CalculateMigrationComplexity(ctx, uuid.New(), []string{clusterID})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
				_, ok := err.(*service.ErrResourceNotFound)
				Expect(ok).To(BeTrue())
			})

			It("returns error when store returns error", func() {
				mockStore.getError = store.ErrRecordNotFound

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
			})
		})

		Context("inventory validation", func() {
			It("returns error when assessment has no full inventory", func() {
				mockStore.assessments[assessmentID] = &model.Assessment{
					ID:          assessmentID,
					OrgID:       testOrgID,
					Username:    testUsername,
					Inventories: []model.AssessmentInventory{},
				}

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("no full inventory"))
			})
		})

		Context("invalid cluster ID", func() {
			It("returns ErrResourceNotFound when cluster ID is not in inventory", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, "other-cluster", defaultOsInfo, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{"non-existent-cluster"})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
				_, ok := err.(*service.ErrResourceNotFound)
				Expect(ok).To(BeTrue())
			})
		})

		Context("missing inventory data", func() {
			It("returns error when osInfo is nil", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
					assessmentID, testUsername, testOrgID, clusterID, nil, defaultDiskTier,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("osInfo"))
			})

			It("returns error when both diskSizeTier and diskComplexityTier are nil", func() {
				// Build inventory with no disk tier data at all (both fields absent)
				noDiskInventory := svcmodel.Inventory{
					Clusters: map[string]svcmodel.InventoryData{
						clusterID: {
							Vms: svcmodel.VMs{
								Total:    10,
								OsInfo:   defaultOsInfo,
								DiskGB:   svcmodel.VMResourceBreakdown{Total: 100},
								CpuCores: svcmodel.VMResourceBreakdown{Total: 40},
								RamGB:    svcmodel.VMResourceBreakdown{Total: 80},
								// DiskSizeTier and DiskComplexityTier intentionally nil
							},
						},
					},
				}
				data, err := json.Marshal(noDiskInventory)
				Expect(err).ToNot(HaveOccurred())
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(assessmentID, testUsername, testOrgID, data)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("diskSizeTier"))
			})

			It("returns error when both diskSizeTier and diskComplexityTier are empty maps", func() {
				// An external client could send {} for either field; empty maps must also
				// trigger the fallback and ultimately the error, not silently return zeros.
				emptyTier := map[string]svcmodel.DiskSizeTierSummary{}
				noDiskInventory := svcmodel.Inventory{
					Clusters: map[string]svcmodel.InventoryData{
						clusterID: {
							Vms: svcmodel.VMs{
								Total:              10,
								OsInfo:             defaultOsInfo,
								DiskGB:             svcmodel.VMResourceBreakdown{Total: 100},
								CpuCores:           svcmodel.VMResourceBreakdown{Total: 40},
								RamGB:              svcmodel.VMResourceBreakdown{Total: 80},
								DiskSizeTier:       &emptyTier,
								DiskComplexityTier: &emptyTier,
							},
						},
					},
				}
				data, err := json.Marshal(noDiskInventory)
				Expect(err).ToNot(HaveOccurred())
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(assessmentID, testUsername, testOrgID, data)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{clusterID})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("diskSizeTier"))
			})
		})

		Context("vCenter-level aggregate (empty clusterID)", func() {
			It("returns complexity using vCenter data when clusterID is empty", func() {
				diskTier := map[string]svcmodel.DiskSizeTierSummary{
					"0-10TiB": {VmCount: 125, TotalSizeTB: 8.5},
				}
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(
					assessmentID, testUsername, testOrgID,
					createTestInventoryWithVcenter(defaultOsInfo, &diskTier, nil),
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{""})

				Expect(err).To(BeNil())
				Expect(result).NotTo(BeNil())
				Expect(result.ComplexityByOS).To(HaveLen(6))
				Expect(result.ComplexityByDisk).To(HaveLen(4))
			})

			It("returns error when vCenter data is nil and clusterID is empty", func() {
				inventory := svcmodel.Inventory{Clusters: map[string]svcmodel.InventoryData{}}
				data, err := json.Marshal(inventory)
				Expect(err).ToNot(HaveOccurred())
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(
					assessmentID, testUsername, testOrgID, data,
				)

				result, err := estimationSrv.CalculateMigrationComplexity(ctx, assessmentID, []string{""})

				Expect(result).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("vcenter"))
			})
		})
	})

	Describe("CalculateMigrationEstimation", func() {
		Context("successful calculation", func() {
			It("excludes out-of-scope VMs and storage from vCenter and selected cluster estimates", func() {
				mixed := svcmodel.InventoryData{Vms: svcmodel.VMs{
					Total: 12, DiskGB: svcmodel.VMResourceBreakdown{Total: 2560},
					ComplexityDistribution: buildComplexityDistribution(map[string]svcmodel.DiskSizeTierSummary{
						"0":  {VmCount: 10, TotalSizeTB: 0.5},
						"-1": {VmCount: 2, TotalSizeTB: 2},
					}),
				}}
				data, err := json.Marshal(svcmodel.Inventory{
					Vcenter: &mixed,
					Clusters: map[string]svcmodel.InventoryData{
						"mixed":  mixed,
						"legacy": {Vms: svcmodel.VMs{Total: 5, DiskGB: svcmodel.VMResourceBreakdown{Total: 128}}},
						"infra": {Vms: svcmodel.VMs{
							Total: 1, DiskGB: svcmodel.VMResourceBreakdown{Total: 10},
							ComplexityDistribution: buildComplexityDistribution(map[string]svcmodel.DiskSizeTierSummary{
								"-1": {VmCount: 1, TotalSizeTB: 0.0097},
							}),
						}},
					},
				})
				Expect(err).NotTo(HaveOccurred())
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(
					assessmentID, testUsername, testOrgID, data,
				)
				for _, tc := range []struct {
					clusters        []string
					storage, checks time.Duration
				}{
					{nil, 512 * time.Second, time.Hour},
					{[]string{"mixed", "legacy", "mixed"}, 640 * time.Second, 90 * time.Minute},
					{[]string{"infra"}, 0, 0},
				} {
					result, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, tc.clusters,
						[]engines.Schema{engines.SchemaNetworkBased}, []estimation.Param{{Key: "transfer_rate_mbps", Value: 8192.0}})
					Expect(err).NotTo(HaveOccurred())
					breakdown := result.Estimation[engines.SchemaNetworkBased].Breakdown
					Expect(breakdown["Storage Migration"].Duration).To(HaveValue(Equal(tc.storage)))
					Expect(breakdown["Post-Migration Checks"].Duration).To(HaveValue(Equal(tc.checks)))
				}
			})

			It("calculates one selected cluster", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
				)

				schemas := []engines.Schema{engines.SchemaNetworkBased}
				results, err := estimationSrv.CalculateMigrationEstimation(
					ctx, assessmentID, []string{clusterID}, schemas, nil,
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(results.Estimation).NotTo(BeEmpty())
			})

			It("aggregates selected clusters while ignoring empty and duplicate IDs", func() {
				const (
					firstCluster  = "cluster-one"
					secondCluster = "cluster-two"
					combined      = "combined"
				)
				inventory := svcmodel.Inventory{Clusters: map[string]svcmodel.InventoryData{
					firstCluster:  {Vms: svcmodel.VMs{Total: 10, DiskGB: svcmodel.VMResourceBreakdown{Total: 100}}},
					secondCluster: {Vms: svcmodel.VMs{Total: 20, DiskGB: svcmodel.VMResourceBreakdown{Total: 200}}},
					combined:      {Vms: svcmodel.VMs{Total: 30, DiskGB: svcmodel.VMResourceBreakdown{Total: 300}}},
				}}
				data, err := json.Marshal(inventory)
				Expect(err).NotTo(HaveOccurred())
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(
					assessmentID, testUsername, testOrgID, data,
				)

				schemas := []engines.Schema{engines.SchemaNetworkBased}
				listResults, err := estimationSrv.CalculateMigrationEstimation(
					ctx, assessmentID, []string{firstCluster, "", firstCluster, secondCluster}, schemas, nil,
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(countOutboxEventsByType(mockStore.outboxEvents, eventwrap.EventTypeKafka)).To(Equal(1))
				expected, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{combined}, schemas, nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(listResults.Estimation).To(Equal(expected.Estimation))
			})

			It("uses vCenter data for an empty cluster list", func() {
				vcenter := svcmodel.InventoryData{Vms: svcmodel.VMs{Total: 30, DiskGB: svcmodel.VMResourceBreakdown{Total: 300}}}
				data, err := json.Marshal(svcmodel.Inventory{Vcenter: &vcenter})
				Expect(err).NotTo(HaveOccurred())
				mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(
					assessmentID, testUsername, testOrgID, data,
				)

				schemas := []engines.Schema{engines.SchemaNetworkBased}
				nilResults, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, nil, schemas, nil)
				Expect(err).NotTo(HaveOccurred())
				emptyResults, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{}, schemas, nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(emptyResults.Estimation).To(Equal(nilResults.Estimation))
			})

			It("rejects lists without valid clusters before publishing an event", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
				)

				for _, clusterIDs := range [][]string{{""}, {"", ""}} {
					results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, clusterIDs, nil, nil)
					Expect(results).To(BeNil())
					Expect(err).To(HaveOccurred())
					var invalidRequest *service.ErrInvalidRequest
					Expect(errors.As(err, &invalidRequest)).To(BeTrue())
				}
				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID, "missing"}, nil, nil)
				Expect(results).To(BeNil())
				Expect(err).To(HaveOccurred())
				results, err = estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{" "}, nil, nil)
				Expect(results).To(BeNil())
				var notFound *service.ErrResourceNotFound
				Expect(errors.As(err, &notFound)).To(BeTrue())
				Expect(countOutboxEventsByType(mockStore.outboxEvents, eventwrap.EventTypeKafka)).To(BeZero())
			})

			It("successfully calculates estimation with valid data", func() {
				// Setup: 10 VMs, 1000 GB disk
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(err).To(BeNil())
				Expect(results).NotTo(BeNil())
				Expect(results.Estimation).To(HaveKey(engines.SchemaNetworkBased))
				Expect(results.Estimation).To(HaveKey(engines.SchemaStorageOffload))
				Expect(results.Estimation[engines.SchemaNetworkBased].MinTotalDuration).To(BeNumerically(">", 0))
				Expect(results.Estimation[engines.SchemaNetworkBased].MaxTotalDuration).To(BeNumerically(">=", results.Estimation[engines.SchemaNetworkBased].MinTotalDuration))
				Expect(results.Estimation[engines.SchemaNetworkBased].Breakdown).NotTo(BeEmpty())

				outboxCount := countOutboxEventsByType(mockStore.outboxEvents, eventwrap.EventTypeKafka)
				Expect(outboxCount).To(Equal(1))
			})

			It("returns breakdown with all registered calculators", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 20, 2000,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(err).To(BeNil())
				Expect(results.Estimation[engines.SchemaNetworkBased].Breakdown).To(HaveKey("Storage Migration"))
				Expect(results.Estimation[engines.SchemaNetworkBased].Breakdown).To(HaveKey("Post-Migration Checks"))
			})

			It("calculates correct total duration as sum of all calculators", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(err).To(BeNil())

				// For each schema, verify MinTotalDuration and MaxTotalDuration are consistent with breakdown
				for _, result := range results.Estimation {
					var expectedMin, expectedMax time.Duration
					for _, est := range result.Breakdown {
						if est.IsRanged() {
							expectedMin += *est.MinDuration
							expectedMax += *est.MaxDuration
						} else {
							expectedMin += *est.Duration
							expectedMax += *est.Duration
						}
					}
					Expect(result.MinTotalDuration).To(Equal(expectedMin))
					Expect(result.MaxTotalDuration).To(Equal(expectedMax))
				}
			})

			It("includes reason text in each calculator result", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 15, 750,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(err).To(BeNil())
				for _, result := range results.Estimation {
					for calcName, est := range result.Breakdown {
						Expect(est.Reason).NotTo(BeEmpty(), "calculator %s should have a reason", calcName)
					}
				}
			})
		})

		Context("assessment not found", func() {
			It("returns ErrResourceNotFound when assessment does not exist", func() {
				nonExistentID := uuid.New()

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, nonExistentID, []string{clusterID}, nil, nil)

				Expect(results).To(BeNil())
				Expect(err).NotTo(BeNil())
				_, ok := err.(*service.ErrResourceNotFound)
				Expect(ok).To(BeTrue(), "expected ErrResourceNotFound")
			})

			It("returns error when store returns error", func() {
				mockStore.getError = store.ErrRecordNotFound

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(results).To(BeNil())
				Expect(err).NotTo(BeNil())
			})
		})

		Context("inventory validation", func() {
			It("returns error when assessment has no full inventory", func() {
				// Create assessment without inventories
				mockStore.assessments[assessmentID] = &model.Assessment{
					ID:          assessmentID,
					Name:        "test-assessment",
					OrgID:       testOrgID,
					Username:    testUsername,
					Inventories: []model.AssessmentInventory{}, // Empty inventories
				}

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(results).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("no full inventory"))
			})
		})

		Context("inventory parsing errors", func() {
			It("returns error when inventory JSON is invalid", func() {
				mockStore.assessments[assessmentID] = &model.Assessment{
					ID:       assessmentID,
					Name:     "test-assessment",
					OrgID:    testOrgID,
					Username: testUsername,
					Inventories: []model.AssessmentInventory{
						{
							ID:           uuid.New(),
							CreatedAt:    time.Now(),
							Inventory:    []byte("invalid json {{{"),
							AssessmentID: assessmentID,
							Version:      2,
						},
					},
				}

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(results).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("failed to unmarshal v2 inventory"))
			})

			It("returns error when inventory has no clusters", func() {
				emptyInventory := svcmodel.Inventory{
					Clusters: map[string]svcmodel.InventoryData{}, // Empty clusters
				}
				data, _ := json.Marshal(emptyInventory)

				mockStore.assessments[assessmentID] = &model.Assessment{
					ID:       assessmentID,
					Name:     "test-assessment",
					OrgID:    testOrgID,
					Username: testUsername,
					Inventories: []model.AssessmentInventory{
						{
							ID:           uuid.New(),
							CreatedAt:    time.Now(),
							Inventory:    data,
							AssessmentID: assessmentID,
							Version:      2,
						},
					},
				}

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(results).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("not found"))
			})
		})

		Context("invalid cluster ID", func() {
			It("returns error when cluster ID not found in inventory", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, "different-cluster", 10, 1000,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{"non-existent-cluster"}, nil, nil)

				Expect(results).To(BeNil())
				Expect(err).NotTo(BeNil())
				Expect(err.Error()).To(ContainSubstring("not found"))
				Expect(err.Error()).To(ContainSubstring("non-existent-cluster"))
			})
		})

		Context("invalid schema", func() {
			It("returns ErrInvalidSchema when an unknown schema name is provided", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, []engines.Schema{"unknown-schema"}, nil)

				Expect(results).To(BeNil())
				Expect(err).NotTo(BeNil())
				_, ok := err.(*service.ErrInvalidSchema)
				Expect(ok).To(BeTrue(), "expected ErrInvalidSchema, got %T: %v", err, err)
			})
		})

		Context("edge cases", func() {
			It("handles zero VMs correctly", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 0, 0,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(err).To(BeNil())
				Expect(results).NotTo(BeNil())
				// Should still have calculators run, just with 0 values
				for _, result := range results.Estimation {
					Expect(result.Breakdown).NotTo(BeEmpty())
				}
			})

			It("handles large values correctly", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 10000, 500000,
				)

				results, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)

				Expect(err).To(BeNil())
				Expect(results).NotTo(BeNil())
				Expect(results.Estimation[engines.SchemaNetworkBased].MinTotalDuration).To(BeNumerically(">", 0))
			})
		})

		Context("when user supplies transfer_rate_mbps override", func() {
			It("uses the user-supplied rate instead of the default", func() {
				mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
					assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
				)

				// Run with default params (nil userParams)
				defaultResults, err := estimationSrv.CalculateMigrationEstimation(
					ctx, assessmentID, []string{clusterID}, []engines.Schema{engines.SchemaNetworkBased}, nil,
				)
				Expect(err).NotTo(HaveOccurred())
				defaultDuration := *defaultResults.Estimation[engines.SchemaNetworkBased].Breakdown["Storage Migration"].Duration

				// Run with a much faster transfer rate — duration must be shorter
				fastResults, err := estimationSrv.CalculateMigrationEstimation(
					ctx, assessmentID, []string{clusterID}, []engines.Schema{engines.SchemaNetworkBased},
					[]estimation.Param{{Key: "transfer_rate_mbps", Value: 10000.0}},
				)
				Expect(err).NotTo(HaveOccurred())
				fastDuration := *fastResults.Estimation[engines.SchemaNetworkBased].Breakdown["Storage Migration"].Duration

				Expect(fastDuration).To(BeNumerically("<", defaultDuration))
			})
		})
	})

	Describe("CalculateMigrationEstimationByComplexity", func() {
		var defaultOsInfo *map[string]svcmodel.OsInfo
		var defaultDiskTier *map[string]svcmodel.DiskSizeTierSummary

		BeforeEach(func() {
			defaultOsInfo = buildOsInfo(map[string]int{
				"Red Hat Enterprise Linux 9 (64-bit)": 100,
			})
			defaultDiskTier = buildDiskSizeTier(map[string]svcmodel.DiskSizeTierSummary{
				"0-100GiB": {VmCount: 100, TotalSizeTB: 5.0},
			})
		})

		It("estimates populated buckets using bucket inventory and user params", func() {
			dist := buildComplexityDistribution(map[string]svcmodel.DiskSizeTierSummary{
				"1":  {VmCount: 30, TotalSizeTB: 5.0},
				"2":  {VmCount: 15, TotalSizeTB: 12.0},
				"-1": {VmCount: 4, TotalSizeTB: 8.0},
			})
			mockStore.assessments[assessmentID] = createTestAssessmentWithComplexityDistribution(
				assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier, dist,
			)

			schemas := []engines.Schema{engines.SchemaNetworkBased}
			params := []estimation.Param{{Key: "transfer_rate_mbps", Value: 8192.0}}
			result, err := estimationSrv.CalculateMigrationEstimationByComplexity(ctx, assessmentID, []string{clusterID}, schemas, params)

			Expect(err).ToNot(HaveOccurred())
			Expect(result.Buckets).To(HaveLen(6))
			Expect(result.Buckets[1].VMCount).To(Equal(30))
			Expect(result.Buckets[1].TotalSizeTB).To(Equal(5.0))
			Expect(result.Buckets[2].VMCount).To(Equal(15))
			Expect(result.Buckets[2].TotalSizeTB).To(Equal(12.0))
			Expect(result.Buckets[5].Score).To(Equal(-1))
			Expect(result.Buckets[5].VMCount).To(Equal(4))
			Expect(result.Buckets[5].TotalSizeTB).To(Equal(8.0))
			Expect(result.BucketEstimations).NotTo(HaveKey(-1))

			// At 8192 Mbps, the converted 5 TiB and 12 TiB take 5120 and 12288 seconds.
			expected := []struct {
				score             int
				storageDuration   time.Duration
				postMigrationTime time.Duration
			}{
				{score: 1, storageDuration: 5120 * time.Second, postMigrationTime: 3 * time.Hour},
				{score: 2, storageDuration: 12288 * time.Second, postMigrationTime: 90 * time.Minute},
			}

			Expect(result.BucketEstimations).To(HaveLen(2))
			for _, want := range expected {
				Expect(result.BucketEstimations).To(HaveKey(want.score))
				schemaResults := result.BucketEstimations[want.score]
				Expect(schemaResults).To(HaveKey(string(engines.SchemaNetworkBased)))
				estimate := schemaResults[string(engines.SchemaNetworkBased)]
				Expect(estimate).NotTo(BeNil())
				Expect(estimate.Breakdown["Storage Migration"].Duration).To(HaveValue(Equal(want.storageDuration)))
				Expect(estimate.Breakdown["Post-Migration Checks"].Duration).To(HaveValue(Equal(want.postMigrationTime)))
				Expect(estimate.MinTotalDuration).To(Equal(want.storageDuration + want.postMigrationTime))
				Expect(estimate.MaxTotalDuration).To(Equal(want.storageDuration + want.postMigrationTime))
			}

			for _, score := range []int{0, 3, 4} {
				Expect(result.BucketEstimations).NotTo(HaveKey(score))
			}
		})

		It("returns error for unknown assessment", func() {
			_, err := estimationSrv.CalculateMigrationEstimationByComplexity(ctx, uuid.New(), []string{clusterID}, nil, nil)
			Expect(err).To(HaveOccurred())
		})

		It("returns error for unknown cluster", func() {
			mockStore.assessments[assessmentID] = createTestAssessmentForComplexity(
				assessmentID, testUsername, testOrgID, clusterID, defaultOsInfo, defaultDiskTier,
			)
			_, err := estimationSrv.CalculateMigrationEstimationByComplexity(ctx, assessmentID, []string{"wrong-cluster"}, nil, nil)
			Expect(err).To(HaveOccurred())
		})

		It("returns buckets from vCenter data when clusterID is empty", func() {
			diskTier := map[string]svcmodel.DiskSizeTierSummary{
				"0-10TiB": {VmCount: 100, TotalSizeTB: 5.0},
			}
			dist := buildComplexityDistribution(map[string]svcmodel.DiskSizeTierSummary{
				"1": {VmCount: 30, TotalSizeTB: 5.0},
			})
			mockStore.assessments[assessmentID] = createTestAssessmentFromRawInventory(
				assessmentID, testUsername, testOrgID,
				createTestInventoryWithVcenter(defaultOsInfo, &diskTier, dist),
			)

			result, err := estimationSrv.CalculateMigrationEstimationByComplexity(ctx, assessmentID, []string{""}, nil, nil)

			Expect(err).ToNot(HaveOccurred())
			Expect(result.Buckets).To(HaveLen(6))
			Expect(result.Buckets[1].VMCount).To(Equal(30))
		})
	})

	Describe("RunEstimation", func() {
		BeforeEach(func() {
			mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
				assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
			)
		})

		It("returns results for each requested schema", func() {
			params := []estimation.Param{
				{Key: "work_hours_per_day", Value: 8.0},
				{Key: "troubleshoot_mins_per_vm", Value: 30.0},
				{Key: "post_migration_engineers", Value: 2},
			}
			results, err := estimationSrv.CalculateMigrationEstimation(
				ctx, assessmentID, []string{clusterID}, []engines.Schema{engines.SchemaNetworkBased}, params,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(results.Estimation).To(HaveKey(engines.SchemaNetworkBased))
			Expect(results.Estimation[engines.SchemaNetworkBased].MinTotalDuration).To(BeNumerically(">", 0))
		})

		It("returns an error for an unknown schema", func() {
			_, err := estimationSrv.CalculateMigrationEstimation(
				ctx, assessmentID, []string{clusterID}, []engines.Schema{"invalid-schema"}, nil,
			)
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("BuildBaseParams", func() {
		It("returns defaults when no user params supplied", func() {
			params := engines.BuildBaseParams()
			Expect(params).NotTo(BeEmpty())
		})

		It("user params override defaults", func() {
			userParams := []estimation.Param{{Key: "work_hours_per_day", Value: 12.0}}
			params := engines.BuildBaseParams(userParams...)
			var found float64
			for _, p := range params {
				if p.Key == "work_hours_per_day" {
					found = p.Value.(float64)
				}
			}
			Expect(found).To(Equal(12.0))
		})
	})

	Describe("BuildBaseParams with inventory inputs", func() {
		It("adds vmCount and totalDiskGB on top of base params", func() {
			base := engines.BuildBaseParams()
			params := engines.BuildBaseParams(append(base,
				estimation.Param{Key: "vm_count", Value: 50},
				estimation.Param{Key: "total_disk_gb", Value: 5000.0},
			)...)
			keys := make(map[string]any)
			for _, p := range params {
				keys[p.Key] = p.Value
			}
			Expect(keys["vm_count"]).To(Equal(50))
			Expect(keys["total_disk_gb"]).To(Equal(5000.0))
		})
	})

	Describe("EventEstimationService event publishing", func() {
		Context("CalculateMigrationComplexity", func() {
			It("does not publish an event when the inner service fails", func() {
				result, err := estimationSrv.CalculateMigrationComplexity(ctx, uuid.New(), []string{clusterID})

				Expect(err).NotTo(BeNil())
				Expect(result).To(BeNil())
				Expect(mockStore.outboxEvents).To(BeEmpty())
			})
		})

		Context("CalculateMigrationEstimation", func() {
			It("does not publish an event when the inner service fails", func() {
				results, err := estimationSrv.CalculateMigrationEstimation(ctx, uuid.New(), []string{clusterID}, nil, nil)

				Expect(err).NotTo(BeNil())
				Expect(results).To(BeNil())
				Expect(mockStore.outboxEvents).To(BeEmpty())
			})
		})
	})

	Describe("ValidateParams", func() {
		BeforeEach(func() {
			mockStore.assessments[assessmentID] = createTestAssessmentForEstimation(
				assessmentID, testUsername, testOrgID, clusterID, 10, 1000,
			)
		})

		It("returns nil for an empty param list", func() {
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, nil)
			Expect(err).To(BeNil())
		})

		It("returns nil for a known key with a valid value", func() {
			params := []estimation.Param{{Key: "work_hours_per_day", Value: 8.0}}
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, params)
			Expect(err).To(BeNil())
		})

		It("returns ErrInvalidEstimationParam for an unknown key", func() {
			params := []estimation.Param{{Key: "unknown_param", Value: 42.0}}
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, params)
			Expect(err).NotTo(BeNil())
			_, ok := err.(*service.ErrInvalidEstimationParam)
			Expect(ok).To(BeTrue(), "expected *ErrInvalidEstimationParam, got %T: %v", err, err)
			Expect(err.Error()).To(ContainSubstring("unknown_param"))
		})

		It("returns ErrInvalidEstimationParam when a value is below its minimum", func() {
			// transfer_rate_mbps has Min=0.1
			params := []estimation.Param{{Key: "transfer_rate_mbps", Value: 0.0}}
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, params)
			Expect(err).NotTo(BeNil())
			_, ok := err.(*service.ErrInvalidEstimationParam)
			Expect(ok).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("transfer_rate_mbps"))
		})

		It("returns ErrInvalidEstimationParam for a non-numeric value", func() {
			params := []estimation.Param{{Key: "work_hours_per_day", Value: "eight"}}
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, params)
			Expect(err).NotTo(BeNil())
			_, ok := err.(*service.ErrInvalidEstimationParam)
			Expect(ok).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("work_hours_per_day"))
		})

		It("returns ErrInvalidEstimationParam for a fractional value on an integer param", func() {
			// post_migration_engineers has Type="integer"
			params := []estimation.Param{{Key: "post_migration_engineers", Value: 1.5}}
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, params)
			Expect(err).NotTo(BeNil())
			_, ok := err.(*service.ErrInvalidEstimationParam)
			Expect(ok).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("post_migration_engineers"))
		})

		It("returns nil for a whole float on an integer param", func() {
			// 2.0 is a valid integer value
			params := []estimation.Param{{Key: "post_migration_engineers", Value: 2.0}}
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, params)
			Expect(err).To(BeNil())
		})

		It("returns nil for a value exactly at the minimum", func() {
			// transfer_rate_mbps Min=0.1; 0.1 is valid
			params := []estimation.Param{{Key: "transfer_rate_mbps", Value: 0.1}}
			_, err := estimationSrv.CalculateMigrationEstimation(ctx, assessmentID, []string{clusterID}, nil, params)
			Expect(err).To(BeNil())
		})
	})

	Describe("GetAggregatedInventoryData", func() {
		It("returns aggregated inventory data for single cluster", func() {
			// This test requires a database setup - use existing test fixtures
			// For now, write the interface test showing expected behavior

			// Setup would create an assessment with inventory containing 2 clusters
			// Execute: fetch with single cluster ID
			// Verify: returns that cluster's data only

			t := GinkgoT()
			t.Skip("TODO: implement with test fixtures")
		})
	})
})
