package v1alpha1_test

import (
	"context"
	"errors"

	model2 "github.com/kubev2v/migration-planner/internal/model"

	"github.com/google/uuid"
	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/api/server"
	handlers "github.com/kubev2v/migration-planner/internal/handlers/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/store/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type assessmentV2ServiceStub struct {
	service.AssessmentServicer
	listAssessments     func(context.Context, *service.AssessmentFilter) ([]model2.AssessmentSummary, error)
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

	Context("GetAssessmentV2", func() {
		It("returns RVTools aggregate data and only the individual vCenters",
			func() {
				main := inventory("", false, 30, uuid.Nil)
				subset := []model2.AssessmentInventory{
					inventory(vcenterID1.String(), true, 10, clusterID1),
					inventory(vcenterID2.String(), true, 20, clusterID2),
				}

				response := getAssessment(service.SourceTypeRvtools, main, subset)

				Expect(response.Data.Data.Vms.Total).To(Equal(30))
				Expect(response.Vcenters).To(ConsistOf(
					HaveField("Id", vcenterID1.String()),
					HaveField("Id", vcenterID2.String()),
				))
			},
		)

		It("returns agent main inventory data with one vCenter subresource",
			func() {
				main := inventory(vcenterID1.String(), false, 30, clusterID1)

				s1 := inventory(vcenterID1.String(), true, 10, clusterID2)

				response := getAssessment(service.SourceTypeAgent, main, []model2.AssessmentInventory{s1})

				Expect(response.Data.Id).To(Equal(vcenterID1.String()))
				Expect(response.Data.Data.Vms.Total).To(Equal(30))
				Expect(response.Vcenters).To(ConsistOf(HaveField("Id", vcenterID1.String())))
			},
		)
	})

	Context("UpdateAssessmentV2", func() {
		name := "updated-assessment"
		invalidName := "invalid name"
		body := &api.AssessmentUpdate{Name: &name}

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
