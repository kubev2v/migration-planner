package v1alpha1_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"time"

	"github.com/kubev2v/migration-planner/internal/util"

	model2 "github.com/kubev2v/migration-planner/internal/model"

	"github.com/google/uuid"
	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/api/server"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/config"
	handlers "github.com/kubev2v/migration-planner/internal/handlers/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

const (
	insertAssessmentStm          = "INSERT INTO assessments (id, created_at, name, username, org_id, owner_first_name, owner_last_name, source_type, source_id) VALUES ('%s', now(), '%s', '%s', '%s', '%s', '%s', '%s', %s);"
	insertAssessmentInventoryStm = "INSERT INTO assessment_inventories (id, created_at, name, is_subset, vcenter_id, vms_count, hosts_count, networks_count, datastores_count, version, inventory, assessment_id) VALUES ('%s', now(), '%s', false, '', 0, 0, 0, 0, 2, '%s'::jsonb, '%s');"
)

type assessmentV2ServiceStub struct {
	service.AssessmentServicer
	listAssessments     func(context.Context, *service.AssessmentFilter) ([]model2.AssessmentSummary, error)
	getGroupInventory   func(uuid.UUID, uuid.UUID) (*model2.AssessmentInventory, error)
	assessment          *model2.Assessment
	updateErr           error
	updatedAssessmentID uuid.UUID
	updatedName         *string
	deleteErr           error
	deletedAssessmentID uuid.UUID
	deletedVCenterID    uuid.UUID
}

func (s *assessmentV2ServiceStub) ListAssessments(ctx context.Context, filter *service.AssessmentFilter) ([]model2.AssessmentSummary, error) {
	return s.listAssessments(ctx, filter)
}

func (s *assessmentV2ServiceStub) GetAssessment(_ context.Context, id uuid.UUID) (*model2.Assessment, error) {
	if id != s.assessment.ID {
		return nil, service.NewErrAssessmentNotFound(id)
	}
	return s.assessment, nil
}

func (s *assessmentV2ServiceStub) GetVcenterInventory(_ context.Context, _, _ uuid.UUID) (*model2.AssessmentInventory, error) {
	return &s.assessment.MainInventory, nil
}

func (s *assessmentV2ServiceStub) GetSubsetGroupInventory(_ context.Context, assessmentID, groupID uuid.UUID) (*model2.AssessmentInventory, error) {
	return s.getGroupInventory(assessmentID, groupID)
}

func (s *assessmentV2ServiceStub) UpdateAssessment(_ context.Context, id uuid.UUID, name *string) (*model2.Assessment, error) {
	s.updatedAssessmentID = id
	s.updatedName = name
	return s.assessment, s.updateErr
}

func (s *assessmentV2ServiceStub) DeleteVCenterInventory(_ context.Context, assessmentID, vcenterID uuid.UUID) error {
	s.deletedAssessmentID = assessmentID
	s.deletedVCenterID = vcenterID
	return s.deleteErr
}

func (s *assessmentV2ServiceStub) DeleteAssessment(_ context.Context, assessmentID uuid.UUID) error {
	s.deletedAssessmentID = assessmentID
	return s.deleteErr
}

var _ = Describe("assessment v2 handler", func() {
	var (
		vcenterID1 = uuid.MustParse("11111111-1111-4111-8111-111111111111")
		vcenterID2 = uuid.MustParse("22222222-2222-4222-8222-222222222222")
		clusterID1 = uuid.MustParse("33333333-3333-4333-8333-333333333333")
		clusterID2 = uuid.MustParse("44444444-4444-4444-8444-444444444444")
	)

	inventory := func(vcenterID string, isSubset bool, totalVMs int, clusterID uuid.UUID) model2.AssessmentInventory {
		return model2.AssessmentInventory{
			VCenterID: vcenterID,
			IsSubset:  isSubset,
			Version:   model.InventoryVersionV2,
			Inventory: model2.Inventory{
				VcenterId: vcenterID,
				Vcenter: &model2.InventoryData{
					Vms: model2.VMs{
						Total: totalVMs,
					},
				},
				Clusters: map[string]model2.InventoryData{
					clusterID.String(): {
						Vms: model2.VMs{
							Total: totalVMs,
						},
					},
				},
			},
		}
	}

	getAssessment := func(sourceType string, main model2.AssessmentInventory, subset []model2.AssessmentInventory) server.GetAssessmentV2200JSONResponse {
		GinkgoHelper()

		assessment := &model2.Assessment{
			ID:                uuid.New(),
			Name:              "test-assessment",
			SourceType:        sourceType,
			MainInventory:     main,
			SubsetInventories: subset,
		}
		handler := handlers.NewServiceHandler(nil, &assessmentV2ServiceStub{assessment: assessment}, nil, nil, nil, nil, nil, nil)

		response, err := handler.GetAssessmentV2(context.Background(), server.GetAssessmentV2RequestObject{Id: assessment.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(response).To(BeAssignableToTypeOf(server.GetAssessmentV2200JSONResponse{}))
		result := response.(server.GetAssessmentV2200JSONResponse)
		Expect(result.Id).To(HaveValue(Equal(assessment.ID)))
		Expect(result.Name).To(HaveValue(Equal("test-assessment")))
		return result
	}

	Context("ListAssessmentsV2", func() {
		agent := model2.AssessmentSummary{ID: uuid.New(), SourceType: service.SourceTypeAgent}
		inventory := model2.AssessmentSummary{ID: uuid.New(), SourceType: service.SourceTypeInventory}
		rvtools := model2.AssessmentSummary{ID: uuid.New(), SourceType: service.SourceTypeRvtools}
		assessmentsBySource := map[string][]model2.AssessmentSummary{
			"":                          {agent, inventory, rvtools},
			service.SourceTypeAgent:     {agent},
			service.SourceTypeInventory: {inventory},
			service.SourceTypeRvtools:   {rvtools},
		}
		sourceType := api.SourceTypeSource
		inventoryType := api.SourceTypeInventory
		rvtoolsType := api.SourceTypeRvtools

		DescribeTable("passes the source filter to the service and returns matching assessments",
			func(sourceType *api.SourceType, expectedSource string, expectedIDs []uuid.UUID) {
				stub := &assessmentV2ServiceStub{
					listAssessments: func(_ context.Context, filter *service.AssessmentFilter) ([]model2.AssessmentSummary, error) {
						Expect(filter.Source).To(Equal(expectedSource))
						return assessmentsBySource[filter.Source], nil
					},
				}
				handler := handlers.NewServiceHandler(nil, stub, nil, nil, nil, nil, nil, nil)

				response, err := handler.ListAssessmentsV2(context.Background(), server.ListAssessmentsV2RequestObject{
					Params: api.ListAssessmentsV2Params{SourceType: sourceType},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(response).To(BeAssignableToTypeOf(server.ListAssessmentsV2200JSONResponse{}))

				assessments := response.(server.ListAssessmentsV2200JSONResponse)
				ids := make([]uuid.UUID, len(assessments))
				for i, assessment := range assessments {
					ids[i] = assessment.Id
				}
				Expect(ids).To(ConsistOf(expectedIDs))
			},
			Entry("omitted sourceType returns all assessments", nil, "", []uuid.UUID{agent.ID, inventory.ID, rvtools.ID}),
			Entry("source maps to agent", &sourceType, service.SourceTypeAgent, []uuid.UUID{agent.ID}),
			Entry("inventory passes through", &inventoryType, service.SourceTypeInventory, []uuid.UUID{inventory.ID}),
			Entry("rvtools passes through", &rvtoolsType, service.SourceTypeRvtools, []uuid.UUID{rvtools.ID}),
		)
	})

	Context("DeleteAssessment", func() {
		It("returns 204 No Content without a response body after successful deletion", func() {
			assessmentID := uuid.New()
			stub := &assessmentV2ServiceStub{}
			handler := handlers.NewServiceHandler(nil, stub, nil, nil, nil, nil, nil, nil)

			response, err := handler.DeleteAssessment(context.Background(), server.DeleteAssessmentRequestObject{Id: assessmentID})
			Expect(err).NotTo(HaveOccurred())
			Expect(stub.deletedAssessmentID).To(Equal(assessmentID))

			recorder := httptest.NewRecorder()
			Expect(response.VisitDeleteAssessmentResponse(recorder)).To(Succeed())
			Expect(recorder.Code).To(Equal(http.StatusNoContent))
			Expect(recorder.Body.String()).To(BeEmpty())
		})
	})

	Context("GetAssessmentV2", func() {
		DescribeTable("returns the assessment source type in the response JSON",
			func(sourceType string, expected api.SourceType) {
				main := inventory(vcenterID1.String(), false, 30, clusterID1)
				response := getAssessment(sourceType, main, nil)

				recorder := httptest.NewRecorder()
				Expect(response.VisitGetAssessmentV2Response(recorder)).To(Succeed())
				var body struct {
					SourceType api.SourceType `json:"sourceType"`
				}
				Expect(json.Unmarshal(recorder.Body.Bytes(), &body)).To(Succeed())
				Expect(body.SourceType).To(Equal(expected))
			},
			Entry("inventory", service.SourceTypeInventory, api.SourceTypeInventory),
			Entry("RVTools", service.SourceTypeRvtools, api.SourceTypeRvtools),
			Entry("agent", service.SourceTypeAgent, api.SourceTypeSource),
		)

		It("returns RVTools aggregate data and distinct cluster rows for the same ID in two vCenters",
			func() {
				main := inventory("", false, 30, uuid.Nil)
				subset := []model2.AssessmentInventory{
					inventory(vcenterID1.String(), true, 10, clusterID1),
					inventory(vcenterID2.String(), true, 20, clusterID1),
				}

				subset[0].Name = "east.xlsx"
				subset[1].Name = "west.xlsx"
				east := subset[0].Inventory.Clusters[clusterID1.String()]
				east.Infra = model2.Infra{
					TotalHosts: 2,
					Hosts: &[]model2.Host{
						{VmotionSupported: util.BoolPtr(false)},
						{VmotionSupported: util.BoolPtr(true)},
					},
					Datastores:        []model2.Datastore{{Type: "vSAN"}},
					CpuOverCommitment: util.FloatPtr(1.5),
				}
				east.ClusterFeatures = &model2.ClusterFeatures{DrsEnabled: util.BoolPtr(false)}
				subset[0].Inventory.Clusters[clusterID1.String()] = east
				west := subset[1].Inventory.Clusters[clusterID1.String()]
				west.Infra = model2.Infra{
					TotalHosts: 1,
					Hosts:      &[]model2.Host{{VmotionSupported: util.BoolPtr(false)}},
					Datastores: []model2.Datastore{{Type: "VMFS"}},
				}
				west.ClusterFeatures = &model2.ClusterFeatures{DrsEnabled: util.BoolPtr(true)}
				subset[1].Inventory.Clusters[clusterID1.String()] = west

				response := getAssessment(service.SourceTypeRvtools, main, subset)

				Expect(response.Data.Data.Vms.Total).To(Equal(30))
				Expect(response.Groups).To(BeNil())
				Expect(response.TotalClusters).To(HaveValue(Equal(2)))
				Expect(response.Clusters).To(HaveValue(ConsistOf(
					api.ClusterSummary{
						Id: clusterID1.String(), VcenterId: vcenterID1.String(), VmCount: 10, HostCount: 2,
						Vmotion: util.BoolPtr(true), Drs: util.BoolPtr(false), Vsan: util.BoolPtr(true),
						CpuOverCommitment: util.FloatPtr(1.5),
					},
					api.ClusterSummary{
						Id: clusterID1.String(), VcenterId: vcenterID2.String(), VmCount: 20, HostCount: 1,
						Vmotion: util.BoolPtr(false), Drs: util.BoolPtr(true), Vsan: util.BoolPtr(false),
					},
				)))
				Expect(response.Vcenters).To(ConsistOf(
					api.VCenterSummary{Id: vcenterID1.String(), ClusterCount: 1},
					api.VCenterSummary{Id: vcenterID2.String(), ClusterCount: 1},
				))
				Expect(response.Files).NotTo(BeNil())
				Expect(*response.Files).To(ConsistOf(
					api.AssessmentRvtoolsFile{VcenterId: vcenterID1.String(), Filename: "east.xlsx"},
					api.AssessmentRvtoolsFile{VcenterId: vcenterID2.String(), Filename: "west.xlsx"},
				))
			},
		)

		It("returns group IDs separately from the agent's main vCenter and clusters",
			func() {
				main := inventory(vcenterID1.String(), false, 30, clusterID1)

				s1 := inventory(vcenterID1.String(), true, 10, clusterID2)
				s1.ID = uuid.New()

				response := getAssessment(service.SourceTypeAgent, main, []model2.AssessmentInventory{s1})

				Expect(response.Data.Id).To(Equal(vcenterID1.String()))
				Expect(response.Data.Data.Vms.Total).To(Equal(30))
				Expect(response.Vcenters).To(ConsistOf(api.VCenterSummary{Id: vcenterID1.String(), ClusterCount: 1}))
				Expect(response.Groups).To(HaveValue(ConsistOf(api.GroupSummary{Id: s1.ID})))
				Expect(response.Clusters).To(HaveValue(ConsistOf(api.ClusterSummary{
					Id: clusterID1.String(), VcenterId: vcenterID1.String(), VmCount: 30,
				})))
				Expect(response.TotalClusters).To(HaveValue(Equal(1)))
				Expect(response.Files).NotTo(BeNil())
				Expect(*response.Files).To(BeEmpty())
			},
		)
	})

	Context("GetSubsetGroupInventory", func() {
		var assessmentID, groupID uuid.UUID
		var group model2.AssessmentInventory
		var stub *assessmentV2ServiceStub

		BeforeEach(func() {
			assessmentID, groupID = uuid.New(), uuid.New()
			group = inventory(vcenterID1.String(), true, 10, clusterID2)
			group.ID = groupID
			stub = &assessmentV2ServiceStub{
				getGroupInventory: func(id, gid uuid.UUID) (*model2.AssessmentInventory, error) {
					Expect(id).To(Equal(assessmentID))
					Expect(gid).To(Equal(groupID))
					return &group, nil
				},
			}
		})

		getGroup := func() server.GetSubsetGroupInventoryResponseObject {
			GinkgoHelper()
			handler := handlers.NewServiceHandler(nil, stub, nil, nil, nil, nil, nil, nil)
			response, err := handler.GetSubsetGroupInventory(context.Background(), server.GetSubsetGroupInventoryRequestObject{
				Id: assessmentID, Gid: groupID,
			})
			Expect(err).NotTo(HaveOccurred())
			return response
		}

		It("passes both IDs and returns the group's inventory and cluster summaries", func() {
			response := getGroup()
			Expect(response).To(BeAssignableToTypeOf(server.GetSubsetGroupInventory200JSONResponse{}))
			result := response.(server.GetSubsetGroupInventory200JSONResponse)
			Expect(result.Data.Id).To(Equal(vcenterID1.String()))
			Expect(result.Data.Data.Vms.Total).To(Equal(10))
			Expect(result.Clusters).To(ConsistOf(api.ClusterSummary{
				Id: clusterID2.String(), VcenterId: vcenterID1.String(), VmCount: 10,
			}))
		})

		It("returns an empty array when the group has no clusters", func() {
			group.Inventory.Clusters = nil
			response := getGroup()
			Expect(response).To(BeAssignableToTypeOf(server.GetSubsetGroupInventory200JSONResponse{}))
			Expect(response.(server.GetSubsetGroupInventory200JSONResponse).Clusters).To(Equal([]api.ClusterSummary{}))
		})

		DescribeTable("maps service errors to HTTP responses",
			func(serviceErr error, expected server.GetSubsetGroupInventoryResponseObject) {
				stub.getGroupInventory = func(_, _ uuid.UUID) (*model2.AssessmentInventory, error) {
					return nil, serviceErr
				}
				Expect(getGroup()).To(BeAssignableToTypeOf(expected))
			},
			Entry("RVTools assessment returns 400", service.NewErrInvalidRequest("RVTools assessments do not support groups"), server.GetSubsetGroupInventory400JSONResponse{}),
			Entry("forbidden returns 403", service.NewErrForbidden("assessment", uuid.Nil.String()), server.GetSubsetGroupInventory403JSONResponse{}),
			Entry("missing assessment returns 404", service.NewErrAssessmentNotFound(uuid.Nil), server.GetSubsetGroupInventory404JSONResponse{}),
			Entry("missing group returns 404", service.NewErrResourceNotFound(uuid.Nil, "group"), server.GetSubsetGroupInventory404JSONResponse{}),
			Entry("unexpected error returns 500", errors.New("database unavailable"), server.GetSubsetGroupInventory500JSONResponse{}),
		)
	})

	Context("UpdateAssessmentV2", func() {
		name := "updated-assessment"
		invalidName := "invalid name"
		body := &api.AssessmentUpdate{Name: &name}

		It("keeps RVTools files in the rename response", func() {
			subset := inventory(vcenterID1.String(), true, 10, clusterID1)
			subset.Name = "east.xlsx"
			assessment := &model2.Assessment{
				ID:                uuid.New(),
				SourceType:        service.SourceTypeRvtools,
				MainInventory:     inventory("", false, 10, uuid.Nil),
				SubsetInventories: []model2.AssessmentInventory{subset},
			}
			handler := handlers.NewServiceHandler(nil, &assessmentV2ServiceStub{assessment: assessment}, nil, nil, nil, nil, nil, nil)

			response, err := handler.UpdateAssessmentV2(context.Background(), server.UpdateAssessmentV2RequestObject{
				Id: assessment.ID, Body: body,
			})

			Expect(err).NotTo(HaveOccurred())
			Expect(response).To(BeAssignableToTypeOf(server.UpdateAssessmentV2200JSONResponse{}))
			files := response.(server.UpdateAssessmentV2200JSONResponse).Files
			Expect(files).NotTo(BeNil())
			Expect(*files).To(Equal([]api.AssessmentRvtoolsFile{
				{VcenterId: vcenterID1.String(), Filename: "east.xlsx"},
			}))
		})

		DescribeTable("returns the expected response",
			func(body *api.AssessmentUpdate, serviceErr error, expected server.UpdateAssessmentV2ResponseObject) {
				assessment := &model2.Assessment{
					ID:            uuid.New(),
					Name:          name,
					SourceType:    service.SourceTypeAgent,
					MainInventory: inventory(vcenterID1.String(), false, 30, clusterID1),
				}
				stub := &assessmentV2ServiceStub{assessment: assessment, updateErr: serviceErr}
				handler := handlers.NewServiceHandler(nil, stub, nil, nil, nil, nil, nil, nil)

				response, err := handler.UpdateAssessmentV2(context.Background(), server.UpdateAssessmentV2RequestObject{
					Id: assessment.ID, Body: body,
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(response).To(BeAssignableToTypeOf(expected))

				if body != nil && body.Name != nil && *body.Name == name {
					Expect(stub.updatedAssessmentID).To(Equal(assessment.ID))
					Expect(stub.updatedName).To(Equal(body.Name))
				} else {
					Expect(stub.updatedAssessmentID).To(Equal(uuid.Nil))
				}

				if success, ok := response.(server.UpdateAssessmentV2200JSONResponse); ok {
					Expect(success.Id).To(HaveValue(Equal(assessment.ID)))
					Expect(success.Name).To(HaveValue(Equal(name)))
					Expect(success.Data.Id).To(Equal(vcenterID1.String()))
					Expect(success.Data.Data.Vms.Total).To(Equal(30))
					Expect(success.Vcenters).To(ConsistOf(HaveField("Id", vcenterID1.String())))
				}
			},
			Entry("nil body returns 400", nil, nil, server.UpdateAssessmentV2400JSONResponse{}),
			Entry("nil name returns 400", &api.AssessmentUpdate{}, nil, server.UpdateAssessmentV2400JSONResponse{}),
			Entry("invalid name returns 400", &api.AssessmentUpdate{Name: &invalidName}, nil, server.UpdateAssessmentV2400JSONResponse{}),
			Entry("resource not found returns 404", body, service.NewErrAssessmentNotFound(uuid.Nil), server.UpdateAssessmentV2404JSONResponse{}),
			Entry("forbidden returns 403", body, service.NewErrForbidden("assessment", uuid.Nil.String()), server.UpdateAssessmentV2403JSONResponse{}),
			Entry("duplicate name returns 400", body, service.NewErrAssessmentDuplicateName(name), server.UpdateAssessmentV2400JSONResponse{}),
			Entry("unexpected service error returns 500", body, errors.New("database unavailable"), server.UpdateAssessmentV2500JSONResponse{}),
			Entry("success returns 200", body, nil, server.UpdateAssessmentV2200JSONResponse{}),
		)
	})

	Context("DeleteVCenterInventory", func() {
		var assessmentID uuid.UUID
		var stub *assessmentV2ServiceStub
		var handler *handlers.ServiceHandler

		BeforeEach(func() {
			assessmentID = uuid.New()
			stub = &assessmentV2ServiceStub{}
			handler = handlers.NewServiceHandler(nil, stub, nil, nil, nil, nil, nil, nil)
		})

		deleteVCenter := func() server.DeleteVCenterResponseObject {
			GinkgoHelper()
			response, err := handler.DeleteVCenter(context.Background(), server.DeleteVCenterRequestObject{
				Id: assessmentID, Vid: vcenterID1,
			})
			Expect(err).NotTo(HaveOccurred())
			return response
		}

		It("passes both IDs to the service and returns 204", func() {
			response := deleteVCenter()
			Expect(response).To(BeAssignableToTypeOf(server.DeleteVCenter204Response{}))
			Expect(stub.deletedAssessmentID).To(Equal(assessmentID))
			Expect(stub.deletedVCenterID).To(Equal(vcenterID1))
		})

		It("returns 404 when the service cannot find the vCenter", func() {
			stub.deleteErr = service.NewErrResourceNotFound(vcenterID1, "vcenter")
			Expect(deleteVCenter()).To(BeAssignableToTypeOf(server.DeleteVCenter404JSONResponse{}))
		})

		It("returns 403 when deletion is forbidden", func() {
			stub.deleteErr = service.NewErrForbidden("assessment", assessmentID.String())
			Expect(deleteVCenter()).To(BeAssignableToTypeOf(server.DeleteVCenter403JSONResponse{}))
		})

		It("returns 500 for an unexpected service error", func() {
			stub.deleteErr = errors.New("database unavailable")
			Expect(deleteVCenter()).To(BeAssignableToTypeOf(server.DeleteVCenter500JSONResponse{}))
		})
	})
})

// createMinimalInventory returns a minimal valid inventory for testing
// with a single VM to satisfy validation requirements
func createMinimalInventory() api.Inventory {
	return api.Inventory{
		VcenterId: "test-vcenter",
		Vcenter: &api.InventoryData{
			Vms: api.VMs{
				Total: 1,
			},
		},
	}
}

func createMinimalInventoryJSON() string {
	return `{"vcenter": {"id": "test-vcenter"}, "vms": {"total": 1}}`
}

var _ = Describe("assessment v2 handler with database", Ordered, func() {
	var (
		s      store.Store
		gormdb *gorm.DB
	)

	BeforeAll(func() {
		cfg, err := config.New()
		Expect(err).To(BeNil())
		db, err := store.InitDB(cfg)
		Expect(err).To(BeNil())

		s = store.NewStore(db)
		gormdb = db
	})

	AfterAll(func() {
		_ = s.Close()
	})

	AfterEach(func() {
		Expect(gormdb.Exec("DELETE FROM assessment_inventories;").Error).To(Succeed())
		Expect(gormdb.Exec("DELETE FROM assessments;").Error).To(Succeed())
		Expect(gormdb.Exec("DELETE FROM sources;").Error).To(Succeed())
	})

	assessmentSummary := func(ctx context.Context, srv *handlers.ServiceHandler, id *uuid.UUID) api.AssessmentV2Summary {
		GinkgoHelper()
		Expect(id).NotTo(BeNil())

		resp, err := srv.ListAssessmentsV2(ctx, server.ListAssessmentsV2RequestObject{})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(BeAssignableToTypeOf(server.ListAssessmentsV2200JSONResponse{}))

		var summary api.AssessmentV2Summary
		Expect(resp.(server.ListAssessmentsV2200JSONResponse)).To(ContainElement(HaveField("Id", *id), &summary))
		return summary
	}

	Context("list assessments", func() {
		collectedAt := time.Date(2025, time.June, 11, 12, 4, 0, 0, time.UTC)
		DescribeTable("returns the main inventory collection time in the summary", func(sourceType, inventoryJSON string, version uint, want *time.Time) {
			assessmentID := uuid.New()
			assessment := model.Assessment{
				ID: assessmentID, Name: "collection-time", OrgID: "admin", Username: "admin", SourceType: sourceType,
			}
			Expect(gormdb.Create(&assessment).Error).To(Succeed())
			if inventoryJSON != "" {
				inventories := []model.AssessmentInventory{
					{ID: uuid.New(), AssessmentID: assessmentID, Name: "main", Version: version, Inventory: []byte(inventoryJSON)},
					{ID: uuid.New(), AssessmentID: assessmentID, Name: "subset", IsSubset: true, Version: 2, Inventory: []byte(`{"collection_time":"2026-01-01T00:00:00Z"}`)},
				}
				Expect(gormdb.Create(&inventories).Error).To(Succeed())
			}

			ctx := auth.NewTokenContext(context.Background(), auth.User{Username: "admin", Organization: "admin"})
			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			summary := assessmentSummary(ctx, srv, &assessmentID)
			if want == nil {
				Expect(summary.CollectionTime).To(BeNil())
			} else {
				Expect(summary.CollectionTime).NotTo(BeNil())
				Expect(summary.CollectionTime.Equal(*want)).To(BeTrue())
			}

			detail, err := s.Assessment().Get(ctx, assessmentID)
			Expect(err).NotTo(HaveOccurred())
			if want == nil {
				Expect(detail.MainInventory.Inventory.CollectionTime).To(BeNil())
			} else {
				Expect(detail.MainInventory.Inventory.CollectionTime).NotTo(BeNil())
				Expect(*summary.CollectionTime).To(BeTemporally("==", *detail.MainInventory.Inventory.CollectionTime))
			}
			body, err := json.Marshal(summary)
			Expect(err).NotTo(HaveOccurred())
			var response map[string]any
			Expect(json.Unmarshal(body, &response)).To(Succeed())
			if want == nil {
				Expect(response).To(HaveKeyWithValue("collectionTime", BeNil()))
			} else {
				Expect(response).To(HaveKeyWithValue("collectionTime", summary.CollectionTime.Format(time.RFC3339)))
			}
		},
			Entry("RVTools", service.SourceTypeRvtools, `{"collection_time":"2025-06-11T12:04:00Z"}`, uint(2), &collectedAt),
			Entry("RVTools with timezone offset", service.SourceTypeRvtools, `{"collection_time":"2025-06-11T15:04:00+03:00"}`, uint(2), &collectedAt),
			Entry("agent", service.SourceTypeAgent, `{"collection_time":"2025-06-11T12:04:00Z"}`, uint(2), &collectedAt),
			Entry("manual inventory", service.SourceTypeInventory, `{"collection_time":"2025-06-11T12:04:00Z"}`, uint(2), &collectedAt),
			Entry("missing collection time", service.SourceTypeRvtools, `{}`, uint(2), nil),
			Entry("null collection time", service.SourceTypeRvtools, `{"collection_time":null}`, uint(2), nil),
			Entry("legacy inventory", service.SourceTypeInventory, `{}`, uint(1), nil),
			Entry("no inventory", service.SourceTypeInventory, "", uint(2), nil),
		)

		It("returns an empty list when no assessments exist", func() {
			user := auth.User{
				Username:     "empty",
				Organization: "empty",
				EmailDomain:  "empty.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.ListAssessmentsV2(ctx, server.ListAssessmentsV2RequestObject{})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.ListAssessmentsV2200JSONResponse{}).String()))

			assessmentList := resp.(server.ListAssessmentsV2200JSONResponse)
			Expect(assessmentList).To(HaveLen(0))
		})

		It("lists assessments without sourceId filtering", func() {
			// Create a source first
			sourceID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID.String(), "admin", "admin"))
			Expect(tx.Error).To(BeNil())

			assessmentID1 := uuid.New()
			assessmentID2 := uuid.New()
			assessmentID3 := uuid.New()

			// Create assessments - one with the sourceID, two without
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID1.String(), "assessment-with-source", "admin", "admin", "John", "Doe", service.SourceTypeAgent, fmt.Sprintf("'%s'", sourceID.String())))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID2.String(), "assessment-without-source", "admin", "admin", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID3.String(), "another-assessment-without-source", "admin", "admin", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			// Create inventories for assessments
			inventoryJSON := `{"vcenter": {"id": "test-vcenter"}}`
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, uuid.New().String(), "test", inventoryJSON, assessmentID1.String()))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, uuid.New().String(), "test", inventoryJSON, assessmentID2.String()))
			Expect(tx.Error).To(BeNil())
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, uuid.New().String(), "test", inventoryJSON, assessmentID3.String()))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
				FirstName:    "John",
				LastName:     "Doe",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.ListAssessmentsV2(ctx, server.ListAssessmentsV2RequestObject{})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.ListAssessmentsV2200JSONResponse{}).String()))

			assessmentList := resp.(server.ListAssessmentsV2200JSONResponse)
			Expect(assessmentList).To(HaveLen(3))
			Expect(assessmentList).To(ContainElement(HaveField("Id", assessmentID1)))
			Expect(assessmentList).To(ContainElement(HaveField("Id", assessmentID2)))
			Expect(assessmentList).To(ContainElement(HaveField("Id", assessmentID3)))
		})
	})

	Context("create assessment", func() {
		It("successfully creates an assessment with JSON body - inventory type", func() {
			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
				FirstName:    "Alice",
				LastName:     "Johnson",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			inventory := createMinimalInventory()

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
				Body: &api.AssessmentForm{
					Name:       "test-assessment",
					SourceType: service.SourceTypeInventory,
					Inventory:  &inventory,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment201JSONResponse{}).String()))

			assessment := resp.(server.CreateAssessment201JSONResponse)
			Expect(assessment.Name).To(HaveValue(Equal("test-assessment")))
			Expect(assessment.SourceType).To(Equal(api.SourceTypeInventory))
			Expect(assessment.Vcenters).To(HaveLen(1))
			summary := assessmentSummary(ctx, srv, assessment.Id)
			Expect(summary.OwnerFirstName).ToNot(BeNil())
			Expect(*summary.OwnerFirstName).To(Equal("Alice"))
			Expect(summary.OwnerLastName).ToNot(BeNil())
			Expect(*summary.OwnerLastName).To(Equal("Johnson"))
		})

		It("verifies owner fields security - populated from user context only", func() {
			// This test verifies the security design: owner fields cannot be spoofed via API requests
			// They are populated from authenticated user context only (like username)
			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
				FirstName:    "RealUser",     // This is what should appear
				LastName:     "RealLastName", // This is what should appear
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			inventory := createMinimalInventory()

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)

			// Note: AssessmentForm schema deliberately excludes owner fields
			// This prevents users from spoofing owner information via API requests
			resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
				Body: &api.AssessmentForm{
					Name:       "security-test-assessment",
					SourceType: service.SourceTypeInventory,
					Inventory:  &inventory,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment201JSONResponse{}).String()))

			assessment := resp.(server.CreateAssessment201JSONResponse)
			Expect(assessment.Name).To(HaveValue(Equal("security-test-assessment")))
			summary := assessmentSummary(ctx, srv, assessment.Id)
			Expect(summary.OwnerFirstName).ToNot(BeNil())
			Expect(*summary.OwnerFirstName).To(Equal("RealUser"))
			Expect(summary.OwnerLastName).ToNot(BeNil())
			Expect(*summary.OwnerLastName).To(Equal("RealLastName"))
		})

		It("successfully creates an assessment with sourceID - agent type", func() {
			// First create a source
			sourceID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID.String(), "admin", "admin"))
			Expect(tx.Error).To(BeNil())

			// Add inventory to the source
			inventoryJSON := createMinimalInventoryJSON()
			tx = gormdb.Exec(fmt.Sprintf("UPDATE sources SET inventory = '%s' WHERE id = '%s';", inventoryJSON, sourceID.String()))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
				Body: &api.AssessmentForm{
					Name:       "agent-assessment",
					SourceType: service.SourceTypeAgent,
					SourceId:   &sourceID,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment201JSONResponse{}).String()))

			assessment := resp.(server.CreateAssessment201JSONResponse)
			Expect(assessment.Name).To(HaveValue(Equal("agent-assessment")))
			Expect(assessment.SourceType).To(Equal(api.SourceTypeSource))
			Expect(assessmentSummary(ctx, srv, assessment.Id).SourceId).To(Equal(&sourceID))
		})

		It("fails to create assessment with empty body", func() {
			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))

			errorResp := resp.(server.CreateAssessment400JSONResponse)
			Expect(errorResp.Message).To(Equal("empty body"))
		})

		It("fails to create assessment with sourceID owned by different user", func() {
			// Create a source for different user
			sourceID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID.String(), "batman", "batman"))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
				Body: &api.AssessmentForm{
					Name:       "forbidden-assessment",
					SourceType: service.SourceTypeAgent,
					SourceId:   &sourceID,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment401JSONResponse{}).String()))
		})

		It("fails to create assessment with sourceID that has no inventory", func() {
			// Create a source without inventory
			sourceID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID.String(), "admin", "admin"))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
				Body: &api.AssessmentForm{
					Name:       "no-inventory-assessment",
					SourceType: service.SourceTypeAgent,
					SourceId:   &sourceID,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))
		})
	})

	Context("create assessment - validation tests", func() {
		var user auth.User
		var ctx context.Context
		var srv *handlers.ServiceHandler

		BeforeEach(func() {
			user = auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx = auth.NewTokenContext(context.TODO(), user)
			srv = handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
		})

		Context("name validation", func() {
			It("fails with empty name", func() {
				inventory := createMinimalInventory()

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "",
						SourceType: service.SourceTypeInventory,
						Inventory:  &inventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))
			})

			It("fails with name containing spaces", func() {
				inventory := createMinimalInventory()

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "invalid name with spaces",
						SourceType: service.SourceTypeInventory,
						Inventory:  &inventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))
			})

			It("fails with name containing special characters", func() {
				inventory := createMinimalInventory()

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "invalid@name#with$special%chars",
						SourceType: service.SourceTypeInventory,
						Inventory:  &inventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))
			})

			It("fails with name too long (over 100 characters)", func() {
				inventory := createMinimalInventory()

				longName := "a"
				for i := 0; i < 101; i++ {
					longName += "a"
				}

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       longName,
						SourceType: service.SourceTypeInventory,
						Inventory:  &inventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))
			})

			It("succeeds with valid name containing allowed characters", func() {
				inventory := createMinimalInventory()

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "valid-name_123_test.assessment",
						SourceType: service.SourceTypeInventory,
						Inventory:  &inventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment201JSONResponse{}).String()))
			})
		})

		Context("sourceType validation", func() {
			It("fails with empty sourceType", func() {
				inventory := createMinimalInventory()

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "test-assessment",
						SourceType: "",
						Inventory:  &inventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))
			})

			It("fails with invalid sourceType", func() {
				inventory := createMinimalInventory()

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "test-assessment",
						SourceType: "invalid-source-type",
						Inventory:  &inventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))
			})

		})

		Context("conditional field validation", func() {
			It("fails when sourceType is 'inventory' but no inventory is provided", func() {
				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "test-assessment",
						SourceType: service.SourceTypeInventory,
						// No inventory provided (nil)
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))

				errorResp := resp.(server.CreateAssessment400JSONResponse)
				Expect(errorResp.Message).To(ContainSubstring("inventory is missing"))
			})

			It("fails when sourceType is 'inventory' but inventory has no vCenter ID", func() {
				emptyInventory := api.Inventory{
					VcenterId: "", // Empty vCenter ID
				}

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "test-assessment",
						SourceType: service.SourceTypeInventory,
						Inventory:  &emptyInventory,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))

				errorResp := resp.(server.CreateAssessment400JSONResponse)
				Expect(errorResp.Message).To(ContainSubstring("inventory has no vCenterID"))
			})

			It("fails when sourceType is 'inventory' but inventory has no VMs", func() {
				// Inventory with vcenter but no VMs
				inventoryNoVMs := api.Inventory{
					VcenterId: "test-vcenter",
					Vcenter: &api.InventoryData{
						Vms: api.VMs{
							Total: 0, // No VMs
						},
					},
				}

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "test-assessment",
						SourceType: service.SourceTypeInventory,
						Inventory:  &inventoryNoVMs,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))

				errorResp := resp.(server.CreateAssessment400JSONResponse)
				Expect(errorResp.Message).To(ContainSubstring("no VMs found in inventory"))
			})

			It("fails when sourceType is 'agent' but source inventory has no VMs", func() {
				// Create a source with inventory that has no VMs
				sourceID := uuid.New()
				tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID.String(), "admin", "admin"))
				Expect(tx.Error).To(BeNil())

				inventoryJSON := `{"vcenter": {"id": "test-vcenter"}, "vms": {"total": 0}}`
				tx = gormdb.Exec(fmt.Sprintf("UPDATE sources SET inventory = '%s' WHERE id = '%s';", inventoryJSON, sourceID.String()))
				Expect(tx.Error).To(BeNil())

				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "test-assessment",
						SourceType: service.SourceTypeAgent,
						SourceId:   &sourceID,
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))

				errorResp := resp.(server.CreateAssessment400JSONResponse)
				Expect(errorResp.Message).To(ContainSubstring("no VMs found in inventory"))
			})

			It("fails when sourceType is 'agent' but no sourceId is provided", func() {
				resp, err := srv.CreateAssessment(ctx, server.CreateAssessmentRequestObject{
					Body: &api.AssessmentForm{
						Name:       "test-assessment",
						SourceType: service.SourceTypeAgent,
						// No sourceId provided
					},
				})
				Expect(err).To(BeNil())
				Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.CreateAssessment400JSONResponse{}).String()))

				errorResp := resp.(server.CreateAssessment400JSONResponse)
				Expect(errorResp.Message).To(ContainSubstring(service.SourceTypeAgent))
			})

		})
	})

	Context("get assessment", func() {
		It("returns 404 for non-existent assessment", func() {
			nonExistentID := uuid.New()

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.GetAssessmentV2(ctx, server.GetAssessmentV2RequestObject{Id: nonExistentID})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.GetAssessmentV2404JSONResponse{}).String()))
		})

		It("returns 403 for assessment owned by different user", func() {
			assessmentID := uuid.New()

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), &ForbiddenAssessmentService{}, nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.GetAssessmentV2(ctx, server.GetAssessmentV2RequestObject{Id: assessmentID})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.GetAssessmentV2403JSONResponse{}).String()))
		})
	})

	Context("update assessment", func() {
		It("successfully updates assessment created from inventory sourceType but keeps same number of inventories", func() {
			assessmentID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "inventory-assessment", "admin", "admin", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			inventoryJSON := `{"vcenter": {"id": "test-vcenter"}}`
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, uuid.New().String(), "test", inventoryJSON, assessmentID.String()))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			updatedName := "updated-inventory-name"
			resp, err := srv.UpdateAssessmentV2(ctx, server.UpdateAssessmentV2RequestObject{
				Id: assessmentID,
				Body: &api.AssessmentUpdate{
					Name: &updatedName,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.UpdateAssessmentV2200JSONResponse{}).String()))

			assessment := resp.(server.UpdateAssessmentV2200JSONResponse)
			Expect(assessment.Name).To(HaveValue(Equal("updated-inventory-name")))
			// Verify it still has only 1 inventory (no new inventory created)
			count := 0
			tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID.String()).Scan(&count)
			Expect(tx.Error).To(BeNil())
			Expect(count).To(Equal(1))
		})

		It("successfully updates assessment created from rvtools sourceType but keeps same number of inventories", func() {
			assessmentID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "rvtools-assessment", "admin", "admin", "John", "Doe", service.SourceTypeRvtools, "NULL"))
			Expect(tx.Error).To(BeNil())

			inventoryJSON := `{"vcenter": {"id": "test-vcenter"}}`
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, uuid.New().String(), "rvtools-assessment", inventoryJSON, assessmentID.String()))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			updatedName := "updated-rvtools-name"
			resp, err := srv.UpdateAssessmentV2(ctx, server.UpdateAssessmentV2RequestObject{
				Id: assessmentID,
				Body: &api.AssessmentUpdate{
					Name: &updatedName,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.UpdateAssessmentV2200JSONResponse{}).String()))

			assessment := resp.(server.UpdateAssessmentV2200JSONResponse)
			Expect(assessment.Name).To(HaveValue(Equal("updated-rvtools-name")))
			// Verify it still has only 1 inventory (no new inventory created)
			count := 0
			tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID.String()).Scan(&count)
			Expect(tx.Error).To(BeNil())
			Expect(count).To(Equal(1))
		})

		It("renames an agent assessment without creating a new inventory", func() {
			// Create a source first
			sourceID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID.String(), "admin", "admin"))
			Expect(tx.Error).To(BeNil())

			// Add inventory to the source
			inventoryJSON := `{"vcenter": {"id": "test-vcenter"}}`
			tx = gormdb.Exec(fmt.Sprintf("UPDATE sources SET inventory = '%s' WHERE id = '%s';", inventoryJSON, sourceID.String()))
			Expect(tx.Error).To(BeNil())

			// Create assessment with agent sourceType
			assessmentID := uuid.New()
			tx = gormdb.Exec(fmt.Sprintf("INSERT INTO assessments (id, created_at, name, username, org_id, owner_first_name, owner_last_name, source_type, source_id) VALUES ('%s', now(), '%s', '%s', '%s', '%s', '%s', '%s', '%s');",
				assessmentID.String(), "agent-assessment", "admin", "admin", "John", "Doe", service.SourceTypeAgent, sourceID.String()))
			Expect(tx.Error).To(BeNil())

			// Create the initial assessment inventory
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, uuid.New().String(), "agent-assessment", inventoryJSON, assessmentID.String()))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			updatedName := "updated-agent-name"
			resp, err := srv.UpdateAssessmentV2(ctx, server.UpdateAssessmentV2RequestObject{
				Id: assessmentID,
				Body: &api.AssessmentUpdate{
					Name: &updatedName,
				},
			})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.UpdateAssessmentV2200JSONResponse{}).String()))

			assessment := resp.(server.UpdateAssessmentV2200JSONResponse)
			Expect(assessment.Name).To(HaveValue(Equal("updated-agent-name")))
			var count int
			tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID.String()).Scan(&count)
			Expect(tx.Error).To(BeNil())
			Expect(count).To(Equal(1))
		})
	})

	Context("delete assessment", func() {
		It("successfully deletes an assessment", func() {
			assessmentID := uuid.New()
			tx := gormdb.Exec(fmt.Sprintf(insertAssessmentStm, assessmentID.String(), "test-assessment", "admin", "admin", "John", "Doe", service.SourceTypeInventory, "NULL"))
			Expect(tx.Error).To(BeNil())

			inventoryJSON := `{"vcenter": {"id": "test-vcenter"}}`
			tx = gormdb.Exec(fmt.Sprintf(insertAssessmentInventoryStm, uuid.New().String(), "test", inventoryJSON, assessmentID.String()))
			Expect(tx.Error).To(BeNil())

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.DeleteAssessment(ctx, server.DeleteAssessmentRequestObject{Id: assessmentID})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.DeleteAssessment204Response{}).String()))

			// Verify assessment is deleted
			count := 0
			tx = gormdb.Raw("SELECT COUNT(*) FROM assessments WHERE id = ?", assessmentID.String()).Scan(&count)
			Expect(tx.Error).To(BeNil())
			Expect(count).To(Equal(0))

			// Verify inventories are deleted due to cascade
			tx = gormdb.Raw("SELECT COUNT(*) FROM assessment_inventories WHERE assessment_id = ?", assessmentID.String()).Scan(&count)
			Expect(tx.Error).To(BeNil())
			Expect(count).To(Equal(0))
		})

		It("returns 404 for non-existent assessment", func() {
			nonExistentID := uuid.New()

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), service.NewAssessmentService(s, nil, nil), nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.DeleteAssessment(ctx, server.DeleteAssessmentRequestObject{Id: nonExistentID})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.DeleteAssessment404JSONResponse{}).String()))
		})

		It("returns 403 for assessment owned by different user", func() {
			assessmentID := uuid.New()

			user := auth.User{
				Username:     "admin",
				Organization: "admin",
				EmailDomain:  "admin.example.com",
			}
			ctx := auth.NewTokenContext(context.TODO(), user)

			srv := handlers.NewServiceHandler(service.NewSourceService(s, nil), &ForbiddenAssessmentService{}, nil, service.NewSizerService(nil, s), nil, nil, nil, nil)
			resp, err := srv.DeleteAssessment(ctx, server.DeleteAssessmentRequestObject{Id: assessmentID})
			Expect(err).To(BeNil())
			Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.DeleteAssessment403JSONResponse{}).String()))
		})
	})
})
