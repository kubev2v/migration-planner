package v1alpha1_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"

	"github.com/google/uuid"
	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/api/server"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/client"
	handlers "github.com/kubev2v/migration-planner/internal/handlers/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	storemappers "github.com/kubev2v/migration-planner/internal/store/mappers"
	"github.com/kubev2v/migration-planner/internal/store/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// MockStore is a mock implementation of store.Store
type MockStore struct {
	assessments     map[uuid.UUID]*model.Assessment
	clusterInputs   map[string]*model.AssessmentClusterSizingInput
	enhancementData map[string]*model.AssessmentEnhancementData
	getError        error
}

func NewMockStore() *MockStore {
	return &MockStore{
		assessments:     make(map[uuid.UUID]*model.Assessment),
		clusterInputs:   make(map[string]*model.AssessmentClusterSizingInput),
		enhancementData: make(map[string]*model.AssessmentEnhancementData),
	}
}

func (m *MockStore) Assessment() store.Assessment {
	return &MockAssessmentStore{store: m}
}

func (m *MockStore) Transaction() store.AssessmentTransaction {
	return nil
}

func (m *MockStore) Authz() store.Authz {
	return nil
}

// ForbiddenAssessmentService is a mock AssessmentServicer that returns ErrForbidden
// from all methods. Used to test handler 403 responses.
type ForbiddenAssessmentService struct{}

func (f *ForbiddenAssessmentService) GetAssessment(_ context.Context, id uuid.UUID) (*svcmodel.Assessment, error) {
	return nil, service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) GetClusterInventory(_ context.Context, id, _ uuid.UUID, _ string) (*svcmodel.InventoryData, error) {
	return nil, service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) GetVcenterInventory(_ context.Context, id, _ uuid.UUID) (*svcmodel.AssessmentInventory, error) {
	return nil, service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) ListAssessments(_ context.Context, _ *service.AssessmentFilter) ([]svcmodel.AssessmentSummary, error) {
	return nil, service.NewErrForbidden("assessment", "list")
}

func (f *ForbiddenAssessmentService) BeginTransaction(_ context.Context, form mappers.TransactionCreateForm) (svcmodel.AssessmentTransaction, error) {
	return svcmodel.AssessmentTransaction{}, service.NewErrForbidden("assessment", form.AssessmentID.String())
}

func (f *ForbiddenAssessmentService) GetTransaction(_ context.Context, _, transactionID uuid.UUID) (svcmodel.AssessmentTransaction, error) {
	return svcmodel.AssessmentTransaction{}, service.NewErrForbidden("transaction", transactionID.String())
}

func (f *ForbiddenAssessmentService) ListTransaction(_ context.Context, _ *service.AssessmentTransactionFilter) ([]svcmodel.AssessmentTransaction, error) {
	return nil, service.NewErrForbidden("transaction", "list")
}

func (f *ForbiddenAssessmentService) UpsertTransactionInventory(_ context.Context, assessmentID, _ uuid.UUID, _ svcmodel.AssessmentInventory) error {
	return service.NewErrForbidden("assessment", assessmentID.String())
}

func (f *ForbiddenAssessmentService) RollbackTransaction(_ context.Context, _, transactionID uuid.UUID) error {
	return service.NewErrForbidden("transaction", transactionID.String())
}

func (f *ForbiddenAssessmentService) CommitTransaction(_ context.Context, _, transactionID uuid.UUID) error {
	return service.NewErrForbidden("transaction", transactionID.String())
}

func (f *ForbiddenAssessmentService) UpdateAssessment(_ context.Context, id uuid.UUID, _ *string) (*svcmodel.Assessment, error) {
	return nil, service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) DeleteAssessment(_ context.Context, id uuid.UUID) error {
	return service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) DeleteVCenterInventory(_ context.Context, id, _ uuid.UUID) error {
	return service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) ShareAssessment(_ context.Context, id uuid.UUID) error {
	return service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) UnshareAssessment(_ context.Context, id uuid.UUID) error {
	return service.NewErrForbidden("assessment", id.String())
}

func (f *ForbiddenAssessmentService) AggregateInventories(_ context.Context, id uuid.UUID, _ ...uuid.UUID) (svcmodel.AssessmentInventory, error) {
	return svcmodel.AssessmentInventory{}, service.NewErrForbidden("assessment", id.String())
}

func (m *MockStore) Source() store.Source {
	panic("Source() not implemented in MockStore for this test")
}

func (m *MockStore) SourceSubsetInventory() store.SourceSubsetInventory {
	panic("SourceSubsetInventory() not implemented in MockStore for this test")
}

func (m *MockStore) Agent() store.Agent {
	panic("Agent() not implemented in MockStore for this test")
}

func (m *MockStore) ImageInfra() store.ImageInfra {
	panic("ImageInfra() not implemented in MockStore for this test")
}

func (m *MockStore) Job() store.Job {
	panic("Job() not implemented in MockStore for this test")
}

func (m *MockStore) PartnerCustomer() store.PartnerCustomer {
	panic("PartnerCustomer() not implemented in MockStore for this test")
}

func (m *MockStore) PrivateKey() store.PrivateKey {
	panic("PrivateKey() not implemented in MockStore for this test")
}

func (m *MockStore) Label() store.Label {
	panic("Label() not implemented in MockStore for this test")
}

func (m *MockStore) ClusterSizingInput() store.ClusterSizingInput {
	return &MockClusterSizingInputStore{store: m}
}

func (m *MockStore) AssessmentEnhancementData() store.AssessmentEnhancementData {
	return &MockAssessmentEnhancementDataStore{store: m}
}

func (m *MockStore) NewTransactionContext(ctx context.Context) (context.Context, error) {
	return ctx, nil
}

func (m *MockStore) Accounts() store.Accounts {
	panic("Accounts() not implemented in MockStore for this test")
}

func (m *MockStore) Outbox() store.Outbox {
	panic("Outbox() not implemented in MockStore for this test")
}

func (m *MockStore) Close() error {
	return nil
}

type MockAssessmentStore struct {
	store *MockStore
}

type MockClusterSizingInputStore struct {
	store *MockStore
}

func (m *MockAssessmentStore) Get(ctx context.Context, id uuid.UUID) (*svcmodel.Assessment, error) {
	if m.store.getError != nil {
		return nil, m.store.getError
	}
	assessment, exists := m.store.assessments[id]
	if !exists {
		return nil, store.ErrRecordNotFound
	}
	domain, err := storemappers.AssessmentFromStore(assessment)
	if err != nil {
		return nil, err
	}
	return &domain, nil
}

func (m *MockAssessmentStore) List(ctx context.Context, filter *store.AssessmentQueryFilter) (svcmodel.AssessmentList, error) {
	panic("List() not implemented in MockAssessmentStore for this test")
}

func (m *MockAssessmentStore) Create(ctx context.Context, assessment svcmodel.Assessment) (*svcmodel.Assessment, error) {
	panic("Create() not implemented in MockAssessmentStore for this test")
}

func (m *MockAssessmentStore) Update(ctx context.Context, assessmentID uuid.UUID, name *string, inventories []svcmodel.AssessmentInventory) (*svcmodel.Assessment, error) {
	panic("Update() not implemented in MockAssessmentStore for this test")
}

func (m *MockAssessmentStore) UpsertInventories(ctx context.Context, inventories ...svcmodel.AssessmentInventory) error {
	panic("UpsertInventories() not implemented in MockAssessmentStore for this test")
}

func (m *MockAssessmentStore) DeleteInventory(ctx context.Context, assessmentID, inventoryID uuid.UUID) error {
	panic("DeleteInventory() not implemented in MockAssessmentStore for this test")
}

func (m *MockAssessmentStore) Delete(ctx context.Context, id uuid.UUID) error {
	panic("Delete() not implemented in MockAssessmentStore for this test")
}

func (m *MockClusterSizingInputStore) Upsert(ctx context.Context, input model.AssessmentClusterSizingInput) (*model.AssessmentClusterSizingInput, error) {
	key := fmt.Sprintf("%s/%s", input.AssessmentID, input.ExternalClusterID)
	copied := input
	m.store.clusterInputs[key] = &copied
	return &copied, nil
}

func (m *MockClusterSizingInputStore) Get(ctx context.Context, assessmentID uuid.UUID, clusterID string) (*model.AssessmentClusterSizingInput, error) {
	key := fmt.Sprintf("%s/%s", assessmentID, clusterID)
	input, exists := m.store.clusterInputs[key]
	if !exists {
		return nil, store.ErrRecordNotFound
	}
	copied := *input
	return &copied, nil
}

type MockAssessmentEnhancementDataStore struct {
	store *MockStore
}

func (m *MockAssessmentEnhancementDataStore) Upsert(ctx context.Context, input model.AssessmentEnhancementData) (*model.AssessmentEnhancementData, error) {
	m.store.enhancementData[input.AssessmentID.String()] = &input
	return &input, nil
}

func (m *MockAssessmentEnhancementDataStore) Get(ctx context.Context, assessmentID uuid.UUID) (*model.AssessmentEnhancementData, error) {
	input, exists := m.store.enhancementData[assessmentID.String()]
	if !exists {
		return nil, store.ErrRecordNotFound
	}
	copied := *input
	return &copied, nil
}

// createTestSizerServer creates an HTTP test server that mocks the sizer service
func createTestSizerServer(response *client.SizerResponse, healthStatus int, healthError bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			if healthError {
				w.WriteHeader(healthStatus)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/api/v1/size/custom" {
			if response == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if err := json.NewEncoder(w).Encode(response); err != nil {
				panic(fmt.Sprintf("failed to encode test response: %v", err))
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func createTestAssessment(id uuid.UUID, username, orgID, clusterID string) *model.Assessment {
	inventoryData := api.InventoryData{
		Vms: api.VMs{
			Total:    10,
			CpuCores: api.VMResourceBreakdown{Total: 40},
			RamGB:    api.VMResourceBreakdown{Total: 80},
		},
	}
	return createTestAssessmentWithInventory(id, username, orgID, api.Inventory{
		Vcenter:  &inventoryData,
		Clusters: map[string]api.InventoryData{clusterID: inventoryData},
	})
}

func createTestAssessmentWithInventory(id uuid.UUID, username, orgID string, inventory api.Inventory) *model.Assessment {
	inventoryBytes, err := json.Marshal(inventory)
	Expect(err).NotTo(HaveOccurred())

	return &model.Assessment{
		ID:       id,
		Name:     "test-assessment",
		OrgID:    orgID,
		Username: username,
		Inventories: []model.AssessmentInventory{
			{
				ID:           uuid.New(),
				CreatedAt:    time.Now(),
				Inventory:    inventoryBytes,
				AssessmentID: id,
				Version:      2,
			},
		},
	}
}

// setupTestHandler creates a handler with a test sizer server and assessment in the store
// If sizerResponse is nil, creates a server that returns errors
// If assessment is nil, no assessment is added to the store
func setupTestHandler(store *MockStore, sizerResponse *client.SizerResponse, assessment *model.Assessment) (*handlers.ServiceHandler, *httptest.Server) {
	if assessment != nil {
		store.assessments[assessment.ID] = assessment
	}
	testServer := createTestSizerServer(sizerResponse, http.StatusOK, false)
	sizerClient := client.NewSizerClient(testServer.URL, 5*time.Second)
	handler := handlers.NewServiceHandler(
		nil,
		service.NewAssessmentService(store, nil, nil),
		nil,
		service.NewSizerService(sizerClient, store),
		nil,
		nil,
		nil,
		nil,
	)
	return handler, testServer
}

func createTestSizerResponse(nodeCount, workerNodes, controlPlaneNodes, totalCPU, totalMemory int) *client.SizerResponse {
	// Build control plane nodes
	controlPlaneNodesList := make([]client.Node, controlPlaneNodes)
	for i := range controlPlaneNodesList {
		controlPlaneNodesList[i] = client.Node{IsControlPlane: true}
	}

	// Build worker nodes
	workerNodesList := make([]client.Node, workerNodes)
	for i := range workerNodesList {
		workerNodesList[i] = client.Node{IsControlPlane: false}
	}

	// Build Advanced zones
	advanced := []client.Zone{}
	if controlPlaneNodes > 0 {
		advanced = append(advanced, client.Zone{
			Zone:  "zone1",
			Nodes: controlPlaneNodesList,
		})
	}
	if workerNodes > 0 {
		zoneName := "zone1"
		if controlPlaneNodes > 0 {
			zoneName = "zone2"
		}
		advanced = append(advanced, client.Zone{
			Zone:  zoneName,
			Nodes: workerNodesList,
		})
	}

	return &client.SizerResponse{
		Success: true,
		Data: client.SizerData{
			NodeCount:   nodeCount,
			TotalCPU:    totalCPU,
			TotalMemory: totalMemory,
			ResourceConsumption: client.ResourceConsumption{
				CPU:    100.0,
				Memory: 200.0,
			},
			Advanced: advanced,
		},
	}
}

var _ = Describe("sizer handler", func() {
	var (
		mockStore    *MockStore
		testServer   *httptest.Server
		sizerClient  *client.SizerClient
		handler      *handlers.ServiceHandler
		ctx          context.Context
		user         auth.User
		assessmentID uuid.UUID
		clusterID    string
	)

	BeforeEach(func() {
		mockStore = NewMockStore()
		user = auth.User{
			Username:     "test-user",
			Organization: "test-org",
			EmailDomain:  "test.example.com",
		}
		ctx = auth.NewTokenContext(context.Background(), user)
		assessmentID = uuid.New()
		clusterID = "cluster-test-123"
	})

	AfterEach(func() {
		if testServer != nil {
			testServer.Close()
		}
	})

	Describe("CalculateAssessmentClusterRequirements", func() {
		Context("successful requests", func() {
			It("successfully returns 200 with valid request", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				Expect(resp).NotTo(BeNil())
				// Check response type
				_, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
			})

			It("successfully accepts 1:8 CPU over-commit ratio", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOverCommitRatio("1:8"),
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue(), "Expected 200 response, handler should accept 1:8 ratio")
				Expect(successResp).NotTo(BeNil())
			})

			It("returns response with all required fields", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				Expect(resp).NotTo(BeNil())

				// Verify response type
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())

				// Verify response contains all required fields
				// Base: 5 total (2 workers + 3 control plane)
				// Failover: max(2, ceil(2*0.10)) = 2 nodes added to workers
				Expect(successResp.ClusterSizing).NotTo(BeZero())
				Expect(successResp.ClusterSizing.TotalNodes).To(Equal(7))
				Expect(successResp.ClusterSizing.WorkerNodes).To(Equal(4))
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(3))
				Expect(successResp.ClusterSizing.FailoverNodes).To(Equal(2))
				Expect(successResp.ClusterSizing.TotalCPU).To(Equal(40))
				Expect(successResp.ClusterSizing.TotalMemory).To(Equal(80))

				Expect(successResp.InventoryTotals).NotTo(BeZero())
				Expect(successResp.InventoryTotals.TotalVMs).To(Equal(10))
				Expect(successResp.InventoryTotals.TotalCPU).To(Equal(40))
				Expect(successResp.InventoryTotals.TotalMemory).To(Equal(80))

				Expect(successResp.ResourceConsumption).NotTo(BeZero())
				Expect(successResp.ResourceConsumption.Cpu).To(Equal(100.0))
				Expect(successResp.ResourceConsumption.Memory).To(Equal(200.0))
			})

			It("returns 200 with hostedControlPlane true and zero control plane nodes in response", func() {
				hostedTrue := true
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
					HostedControlPlane:    &hostedTrue,
					// Control plane fields must not be specified when hostedControlPlane is true
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(createTestSizerResponse(4, 4, 0, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				Expect(resp).NotTo(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(0))
				Expect(successResp.ClusterSizing.WorkerNodes).To(Equal(6))
				Expect(successResp.ClusterSizing.TotalNodes).To(Equal(6))
			})

			type hostedControlPlaneValidationCase struct {
				name          string
				setupRequest  func(*api.ClusterRequirementsRequest)
				expectedError string
			}

			hostedControlPlaneValidationCases := []hostedControlPlaneValidationCase{
				{
					name: "returns 400 when hostedControlPlane is true and controlPlaneNodeCount is specified",
					setupRequest: func(req *api.ClusterRequirementsRequest) {
						count := api.ClusterRequirementsRequestControlPlaneNodeCount(3)
						req.ControlPlaneNodeCount = &count
					},
					expectedError: "controlPlaneNodeCount cannot be specified when hostedControlPlane is true",
				},
				{
					name: "returns 400 when hostedControlPlane is true and controlPlaneCPU is specified",
					setupRequest: func(req *api.ClusterRequirementsRequest) {
						cpu := 8
						req.ControlPlaneCPU = &cpu
					},
					expectedError: "controlPlaneCPU cannot be specified when hostedControlPlane is true",
				},
				{
					name: "returns 400 when hostedControlPlane is true and controlPlaneMemory is specified",
					setupRequest: func(req *api.ClusterRequirementsRequest) {
						memory := 16
						req.ControlPlaneMemory = &memory
					},
					expectedError: "controlPlaneMemory cannot be specified when hostedControlPlane is true",
				},
				{
					name: "returns 400 when hostedControlPlane is true and controlPlaneSchedulable is specified",
					setupRequest: func(req *api.ClusterRequirementsRequest) {
						schedulable := false
						req.ControlPlaneSchedulable = &schedulable
					},
					expectedError: "controlPlaneSchedulable cannot be specified when hostedControlPlane is true",
				},
			}

			for _, tc := range hostedControlPlaneValidationCases {
				tc := tc
				It(tc.name, func() {
					hostedTrue := true
					request := &api.ClusterRequirementsRequest{
						ClusterId:             clusterID,
						CpuOverCommitRatio:    api.CpuOneToFour,
						MemoryOverCommitRatio: api.MemoryOneToTwo,
						WorkerNodeCPU:         8,
						WorkerNodeMemory:      16,
						HostedControlPlane:    &hostedTrue,
					}
					tc.setupRequest(request)

					mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
					handler = handlers.NewServiceHandler(
						nil,
						service.NewAssessmentService(mockStore, nil, nil),
						nil,
						nil,
						nil,
						nil,
						nil,
						nil,
					)

					resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
						Id:   assessmentID,
						Body: request,
					})

					Expect(err).To(BeNil())
					Expect(resp).NotTo(BeNil())
					errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
					Expect(ok).To(BeTrue())
					Expect(errorResp.Message).To(Equal(tc.expectedError))
				})
			}

			intPtr := func(v int) *int { return &v }
			cases := []struct {
				name    string
				cpu     int
				mem     int
				threads *int
			}{
				{name: "successfully processes request with SMT enabled (16C/32T)", cpu: 16, mem: 128, threads: intPtr(32)},
				{name: "successfully processes request without SMT (backward compatibility)", cpu: 16, mem: 128, threads: nil},
				{name: "successfully processes request with threads equal to cores (no SMT)", cpu: 16, mem: 128, threads: intPtr(16)},
			}

			for _, tc := range cases {
				tc := tc
				It(tc.name, func() {
					request := &api.ClusterRequirementsRequest{
						ClusterId:             clusterID,
						CpuOverCommitRatio:    api.CpuOneToFour,
						MemoryOverCommitRatio: api.MemoryOneToTwo,
						WorkerNodeCPU:         tc.cpu,
						WorkerNodeThreads:     tc.threads,
						WorkerNodeMemory:      tc.mem,
					}

					mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
					testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
					sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
					handler = handlers.NewServiceHandler(
						nil,
						service.NewAssessmentService(mockStore, nil, nil),
						nil,
						service.NewSizerService(sizerClient, mockStore),
						nil,
						nil,
						nil,
						nil,
					)

					resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
						Id:   assessmentID,
						Body: request,
					})

					Expect(err).To(BeNil())
					Expect(resp).NotTo(BeNil())
					_, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
					Expect(ok).To(BeTrue())
				})
			}

			It("uses default control plane CPU and memory when not provided", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				sizerResponse := createTestSizerResponse(5, 2, 3, 40, 80)
				handler, testServer = setupTestHandler(mockStore, sizerResponse, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				Expect(resp).NotTo(BeNil())
				_, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
			})

			It("uses custom control plane CPU and memory when provided", func() {
				customCPU := 8
				customMemory := 32
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
					ControlPlaneCPU:       &customCPU,
					ControlPlaneMemory:    &customMemory,
				}

				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				sizerResponse := createTestSizerResponse(5, 2, 3, 40, 80)
				handler, testServer = setupTestHandler(mockStore, sizerResponse, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				Expect(resp).NotTo(BeNil())
				_, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
			})

			It("successfully handles single node cluster (1 control plane)", func() {
				one := api.ClusterRequirementsRequestControlPlaneNodeCountN1
				controlPlaneSchedulable := true
				request := &api.ClusterRequirementsRequest{
					ClusterId:               clusterID,
					CpuOverCommitRatio:      api.CpuOneToFour,
					MemoryOverCommitRatio:   api.MemoryOneToTwo,
					WorkerNodeCPU:           8,
					WorkerNodeMemory:        16,
					ControlPlaneNodeCount:   &one,
					ControlPlaneSchedulable: &controlPlaneSchedulable,
				}

				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				sizerResponse := createTestSizerResponse(1, 0, 1, 40, 80)
				handler, testServer = setupTestHandler(mockStore, sizerResponse, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				Expect(resp).NotTo(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(1))
				Expect(successResp.ClusterSizing.TotalNodes).To(Equal(1))
				Expect(successResp.ClusterSizing.WorkerNodes).To(Equal(0))
				Expect(successResp.ClusterSizing.FailoverNodes).To(Equal(0))
			})

			It("successfully handles HA cluster (3 control plane) - explicit", func() {
				three := api.ClusterRequirementsRequestControlPlaneNodeCountN3
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
					ControlPlaneNodeCount: &three,
				}

				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				sizerResponse := createTestSizerResponse(5, 2, 3, 40, 80)
				handler, testServer = setupTestHandler(mockStore, sizerResponse, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				Expect(resp).NotTo(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(3))
			})

			It("defaults to 3 control plane nodes when controlPlaneNodeCount is not provided", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
					// ControlPlaneNodeCount is nil - should default to 3
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(3))
			})

		})

		Context("compact mode validation", func() {
			It("successfully accepts compact mode with valid configuration", func() {
				compactTrue := true
				three := api.ClusterRequirementsRequestControlPlaneNodeCountN3
				schedulableTrue := true
				request := &api.ClusterRequirementsRequest{
					ClusterId:               clusterID,
					CpuOverCommitRatio:      api.CpuOneToFour,
					MemoryOverCommitRatio:   api.MemoryOneToTwo,
					WorkerNodeCPU:           8,
					WorkerNodeMemory:        16,
					CompactMode:             &compactTrue,
					ControlPlaneNodeCount:   &three,
					ControlPlaneSchedulable: &schedulableTrue,
				}

				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				sizerResponse := createTestSizerResponse(3, 0, 3, 40, 80)
				handler, testServer = setupTestHandler(mockStore, sizerResponse, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.TotalNodes).To(Equal(3))
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(3))
				Expect(successResp.ClusterSizing.WorkerNodes).To(Equal(0))
				Expect(successResp.ClusterSizing.FailoverNodes).To(Equal(0))
			})

			DescribeTable("returns 400 for invalid compact mode configurations",
				func(setupRequest func(*api.ClusterRequirementsRequest), expectedError string) {
					request := &api.ClusterRequirementsRequest{
						ClusterId:             clusterID,
						CpuOverCommitRatio:    api.CpuOneToFour,
						MemoryOverCommitRatio: api.MemoryOneToTwo,
						WorkerNodeCPU:         8,
						WorkerNodeMemory:      16,
					}
					setupRequest(request)

					handler = handlers.NewServiceHandler(
						nil,
						service.NewAssessmentService(mockStore, nil, nil),
						nil,
						nil,
						nil,
						nil,
						nil,
						nil,
					)

					resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
						Id:   assessmentID,
						Body: request,
					})

					Expect(err).To(BeNil())
					errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
					Expect(ok).To(BeTrue())
					Expect(errorResp.Message).To(Equal(expectedError))
				},
				Entry("compact mode and hosted control plane are both true",
					func(req *api.ClusterRequirementsRequest) {
						compactTrue := true
						hostedTrue := true
						req.CompactMode = &compactTrue
						req.HostedControlPlane = &hostedTrue
					},
					"compactMode cannot be true when hostedControlPlane is true",
				),
				Entry("compact mode with controlPlaneNodeCount != 3 (test with 1)",
					func(req *api.ClusterRequirementsRequest) {
						compactTrue := true
						one := api.ClusterRequirementsRequestControlPlaneNodeCountN1
						schedulableTrue := true
						req.CompactMode = &compactTrue
						req.ControlPlaneNodeCount = &one
						req.ControlPlaneSchedulable = &schedulableTrue
					},
					"compactMode requires controlPlaneNodeCount to be 3",
				),
				Entry("compact mode with controlPlaneSchedulable=false",
					func(req *api.ClusterRequirementsRequest) {
						compactTrue := true
						three := api.ClusterRequirementsRequestControlPlaneNodeCountN3
						schedulableFalse := false
						req.CompactMode = &compactTrue
						req.ControlPlaneNodeCount = &three
						req.ControlPlaneSchedulable = &schedulableFalse
					},
					"compactMode requires controlPlaneSchedulable to be true",
				),
				Entry("compact mode with controlPlaneSchedulable=nil",
					func(req *api.ClusterRequirementsRequest) {
						compactTrue := true
						three := api.ClusterRequirementsRequestControlPlaneNodeCountN3
						req.CompactMode = &compactTrue
						req.ControlPlaneNodeCount = &three
						// ControlPlaneSchedulable is nil
					},
					"compactMode requires controlPlaneSchedulable to be true",
				),
			)
		})

		Context("backward compatibility", func() {
			It("SNO mode still works when compactMode not specified", func() {
				one := api.ClusterRequirementsRequestControlPlaneNodeCountN1
				schedulableTrue := true
				request := &api.ClusterRequirementsRequest{
					ClusterId:               clusterID,
					CpuOverCommitRatio:      api.CpuOneToFour,
					MemoryOverCommitRatio:   api.MemoryOneToTwo,
					WorkerNodeCPU:           8,
					WorkerNodeMemory:        16,
					ControlPlaneNodeCount:   &one,
					ControlPlaneSchedulable: &schedulableTrue,
					// CompactMode is nil
				}

				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				sizerResponse := createTestSizerResponse(1, 0, 1, 40, 80)
				handler, testServer = setupTestHandler(mockStore, sizerResponse, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.TotalNodes).To(Equal(1))
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(1))
				Expect(successResp.ClusterSizing.WorkerNodes).To(Equal(0))
			})

			It("HA mode still works when compactMode not specified", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
					// CompactMode is nil
					// ControlPlaneNodeCount defaults to 3
				}

				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				sizerResponse := createTestSizerResponse(5, 2, 3, 40, 80)
				handler, testServer = setupTestHandler(mockStore, sizerResponse, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				successResp, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(3))
				Expect(successResp.ClusterSizing.WorkerNodes).To(BeNumerically(">", 0))
			})
		})

		Context("validation errors", func() {
			It("returns 400 when request body is nil", func() {
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: nil,
				})

				Expect(err).To(BeNil())
				_, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
			})

			It("uses the vCenter aggregate when clusterId is empty", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             "",
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				vcenterData := api.InventoryData{Vms: api.VMs{Total: 10, CpuCores: api.VMResourceBreakdown{Total: 40}, RamGB: api.VMResourceBreakdown{Total: 80}}}
				clusterData := api.InventoryData{Vms: api.VMs{Total: 2, CpuCores: api.VMResourceBreakdown{Total: 8}, RamGB: api.VMResourceBreakdown{Total: 16}}}
				mockStore.assessments[assessmentID] = createTestAssessmentWithInventory(assessmentID, user.Username, user.Organization, api.Inventory{
					Vcenter:  &vcenterData,
					Clusters: map[string]api.InventoryData{clusterID: clusterData},
				})
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				response, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(response.InventoryTotals).To(Equal(api.InventoryTotals{TotalVMs: 10, TotalCPU: 40, TotalMemory: 80}))
			})

			It("accepts valid clusterId format", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				_, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
			})

			It("returns 404 when clusterId is not in the inventory", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}
				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, "different-cluster")
				handler, testServer = setupTestHandler(mockStore, nil, assessment)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				_, ok := resp.(server.CalculateAssessmentClusterRequirements404JSONResponse)
				Expect(ok).To(BeTrue())
			})

			It("returns 400 when worker node CPU is zero", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         0,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("worker node size must be greater than zero"))
			})

			It("returns 400 when worker node memory is zero", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      0,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("worker node size must be greater than zero"))
			})

			It("returns 400 when CPU over-commit ratio is invalid", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOverCommitRatio("1:3"),
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("invalid CPU over-commit ratio"))
				Expect(errorResp.Message).To(ContainSubstring("1:3"))
			})

			It("returns 400 when memory over-commit ratio is invalid", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOverCommitRatio("1:6"),
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("invalid memory over-commit ratio"))
				Expect(errorResp.Message).To(ContainSubstring("1:6"))
			})

			It("returns 400 when CPU over-commit ratio 1:10 is used", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOverCommitRatio("1:10"),
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("invalid CPU over-commit ratio"))
				Expect(errorResp.Message).To(ContainSubstring("1:10"))
				Expect(errorResp.Message).To(ContainSubstring("Valid values are: 1:1, 1:2, 1:4, 1:6, 1:8"))
			})

			It("returns 400 when workerNodeThreads is less than workerNodeCPU", func() {
				threads := 8
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         16,
					WorkerNodeThreads:     &threads,
					WorkerNodeMemory:      128,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("workerNodeThreads (8) must be >= workerNodeCPU (16)"))
			})

			It("returns 400 when workerNodeThreads is below minimum", func() {
				threads := 1
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeThreads:     &threads,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("workerNodeThreads must be at least 2"))
			})

			It("returns 400 when workerNodeThreads exceeds maximum", func() {
				threads := 2001
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         200,
					WorkerNodeThreads:     &threads,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("workerNodeThreads must be at most 2000"))
			})

			invalidControlPlaneNodeCounts := []int{0, 2, 4, 5, 10}
			for _, invalidCount := range invalidControlPlaneNodeCounts {
				It(fmt.Sprintf("returns 400 when controlPlaneNodeCount is invalid (%d)", invalidCount), func() {
					invalidValue := api.ClusterRequirementsRequestControlPlaneNodeCount(invalidCount)
					request := &api.ClusterRequirementsRequest{
						ClusterId:             clusterID,
						CpuOverCommitRatio:    api.CpuOneToFour,
						MemoryOverCommitRatio: api.MemoryOneToTwo,
						WorkerNodeCPU:         8,
						WorkerNodeMemory:      16,
						ControlPlaneNodeCount: &invalidValue,
					}

					testServer = createTestSizerServer(nil, http.StatusOK, false)
					sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
					handler = handlers.NewServiceHandler(
						nil,
						service.NewAssessmentService(mockStore, nil, nil),
						nil,
						service.NewSizerService(sizerClient, mockStore),
						nil,
						nil,
						nil,
						nil,
					)

					resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
						Id:   assessmentID,
						Body: request,
					})

					Expect(err).To(BeNil())
					errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
					Expect(ok).To(BeTrue())
					Expect(errorResp.Message).To(ContainSubstring("invalid controlPlaneNodeCount"))
				})
			}

		})

		Context("not found errors", func() {
			It("returns 404 when assessment not found", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				// Don't add assessment to mockStore, so it will be not found
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements404JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).NotTo(BeEmpty())
			})
		})

		Context("authorization errors", func() {
			It("returns 403 when user doesn't own assessment (different username)", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					&ForbiddenAssessmentService{},
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements403JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("forbidden"))
			})

			It("returns 403 when user doesn't own assessment (different organization)", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					&ForbiddenAssessmentService{},
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements403JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("forbidden"))
			})

			It("allows access when user owns assessment", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				_, ok := resp.(server.CalculateAssessmentClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
			})
		})

		Context("service errors", func() {
			It("returns 503 when sizer service health check fails", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(nil, http.StatusServiceUnavailable, true)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements503JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("sizer service unavailable"))
			})
		})

		Context("internal errors", func() {
			It("returns 500 when assessment service returns non-NotFound error", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.getError = errors.New("database error")
				// Create handler with mockStore that has getError set
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements500JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("failed to get assessment"))
			})

			It("returns 400 when cluster has invalid inventory", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				// Create assessment with empty cluster (0 VMs, 0 CPU, 0 Memory)
				assessment := createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				// Override inventory to have empty cluster
				assessment.Inventories[0].Inventory = []byte(`{"clusters":{"` + clusterID + `":{"vms":{"total":0,"cpu_cores":{"total":0},"ram_gb":{"total":0}}}}}`)
				mockStore.assessments[assessmentID] = assessment
				testServer = createTestSizerServer(nil, http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements400JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("invalid inventory"))
			})

			It("returns 500 when CalculateClusterRequirements returns error", func() {
				request := &api.ClusterRequirementsRequest{
					ClusterId:             clusterID,
					CpuOverCommitRatio:    api.CpuOneToFour,
					MemoryOverCommitRatio: api.MemoryOneToTwo,
					WorkerNodeCPU:         8,
					WorkerNodeMemory:      16,
				}

				mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
				testServer = createTestSizerServer(nil, http.StatusInternalServerError, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil, // sourceService
					service.NewAssessmentService(mockStore, nil, nil),
					nil, // jobService
					service.NewSizerService(sizerClient, mockStore),
					nil, // estimationService
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateAssessmentClusterRequirements(ctx, server.CalculateAssessmentClusterRequirementsRequestObject{
					Id:   assessmentID,
					Body: request,
				})

				Expect(err).To(BeNil())
				errorResp, ok := resp.(server.CalculateAssessmentClusterRequirements500JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(errorResp.Message).To(ContainSubstring("failed to calculate cluster requirements"))
			})
		})
	})

	Describe("CalculateClusterRequirements", func() {
		validStandaloneBody := func() *api.StandaloneClusterRequirementsRequest {
			return &api.StandaloneClusterRequirementsRequest{
				TotalVMs:              10,
				TotalCPU:              40,
				TotalMemory:           80,
				CpuOverCommitRatio:    api.CpuOneToFour,
				MemoryOverCommitRatio: api.MemoryOneToTwo,
				WorkerNodeCPU:         8,
				WorkerNodeMemory:      16,
			}
		}

		Context("successful requests", func() {
			It("returns 200 with valid standalone request", func() {
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)

				resp, err := handler.CalculateClusterRequirements(ctx, server.CalculateClusterRequirementsRequestObject{
					Body: validStandaloneBody(),
				})

				Expect(err).To(BeNil())
				successResp, ok := resp.(server.CalculateClusterRequirements200JSONResponse)
				Expect(ok).To(BeTrue())
				Expect(successResp.ClusterSizing.TotalNodes).To(Equal(7))
				Expect(successResp.ClusterSizing.WorkerNodes).To(Equal(4))
				Expect(successResp.ClusterSizing.ControlPlaneNodes).To(Equal(3))
				Expect(successResp.ResourceConsumption.Cpu).To(Equal(100.0))
				Expect(successResp.ResourceConsumption.Memory).To(Equal(200.0))
			})
		})

		Context("validation errors", func() {
			BeforeEach(func() {
				testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
				sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
				handler = handlers.NewServiceHandler(
					nil,
					service.NewAssessmentService(mockStore, nil, nil),
					nil,
					service.NewSizerService(sizerClient, mockStore),
					nil,
					nil,
					nil,
					nil,
				)
			})

			DescribeTable("returns 400",
				func(body *api.StandaloneClusterRequirementsRequest, exact, substr string) {
					resp, err := handler.CalculateClusterRequirements(ctx, server.CalculateClusterRequirementsRequestObject{
						Body: body,
					})
					Expect(err).To(BeNil())
					errorResp, ok := resp.(server.CalculateClusterRequirements400JSONResponse)
					Expect(ok).To(BeTrue())
					if exact != "" {
						Expect(errorResp.Message).To(Equal(exact))
					} else {
						Expect(errorResp.Message).To(ContainSubstring(substr))
					}
				},
				Entry("nil body", nil, "empty body", ""),
				Entry("zero total VMs", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					b.TotalVMs = 0
					return &b
				}(), "totalVMs must be greater than zero", ""),
				Entry("invalid CPU over-commit ratio", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					b.CpuOverCommitRatio = api.CpuOverCommitRatio("1:3")
					return &b
				}(), "", "invalid CPU over-commit ratio"),
				Entry("invalid memory over-commit ratio", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					b.MemoryOverCommitRatio = api.MemoryOverCommitRatio("1:6")
					return &b
				}(), "", "invalid memory over-commit ratio"),
				Entry("hosted control plane with controlPlaneCPU set", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					hosted := true
					cp := 6
					b.HostedControlPlane = &hosted
					b.ControlPlaneCPU = &cp
					return &b
				}(), "", "controlPlaneCPU cannot be specified when hostedControlPlane is true"),
				Entry("single-node cluster without schedulable control plane", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					n1 := api.N1
					b.ControlPlaneNodeCount = &n1
					return &b
				}(), "", "single-node clusters require schedulable control planes"),
				Entry("workerNodeThreads below minimum", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					threads := 1
					b.WorkerNodeThreads = &threads
					return &b
				}(), "", "workerNodeThreads must be at least 2"),
				Entry("workerNodeThreads exceeds maximum", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					b.WorkerNodeCPU = 200
					threads := 2001
					b.WorkerNodeThreads = &threads
					return &b
				}(), "", "workerNodeThreads must be at most 2000"),
				Entry("workerNodeThreads less than workerNodeCPU", func() *api.StandaloneClusterRequirementsRequest {
					b := *validStandaloneBody()
					b.WorkerNodeCPU = 16
					threads := 8
					b.WorkerNodeThreads = &threads
					return &b
				}(), "", "workerNodeThreads (8) must be >= workerNodeCPU (16)"),
			)
		})

		Context("sizer dependency errors", func() {
			DescribeTable("returns 503 or 500",
				func(sizerResponse *client.SizerResponse, healthStatus int, healthError bool, expect503 bool) {
					testServer = createTestSizerServer(sizerResponse, healthStatus, healthError)
					sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
					handler = handlers.NewServiceHandler(
						nil,
						service.NewAssessmentService(mockStore, nil, nil),
						nil,
						service.NewSizerService(sizerClient, mockStore),
						nil,
						nil,
						nil,
						nil,
					)

					resp, err := handler.CalculateClusterRequirements(ctx, server.CalculateClusterRequirementsRequestObject{
						Body: validStandaloneBody(),
					})
					Expect(err).To(BeNil())
					if expect503 {
						errorResp, ok := resp.(server.CalculateClusterRequirements503JSONResponse)
						Expect(ok).To(BeTrue())
						Expect(errorResp.Message).To(ContainSubstring("sizer service unavailable"))
					} else {
						errorResp, ok := resp.(server.CalculateClusterRequirements500JSONResponse)
						Expect(ok).To(BeTrue())
						Expect(errorResp.Message).To(ContainSubstring("failed to calculate cluster requirements"))
					}
				},
				Entry("when sizer health check fails", createTestSizerResponse(5, 2, 3, 40, 80), http.StatusServiceUnavailable, true, true),
				Entry("when sizer sizing call fails", nil, http.StatusOK, false, false),
			)
		})
	})

	Describe("GetAssessmentClusterRequirementsStoredInput", func() {
		BeforeEach(func() {
			mockStore.assessments[assessmentID] = createTestAssessment(assessmentID, user.Username, user.Organization, clusterID)
			testServer = createTestSizerServer(createTestSizerResponse(5, 2, 3, 40, 80), http.StatusOK, false)
			sizerClient = client.NewSizerClient(testServer.URL, 5*time.Second)
			handler = handlers.NewServiceHandler(
				nil,
				service.NewAssessmentService(mockStore, nil, nil),
				nil,
				service.NewSizerService(sizerClient, mockStore),
				nil,
				nil,
				nil,
				nil,
			)
		})

		It("returns 200 with sparse stored payload", func() {
			workerCPU := 16
			hosted := true
			key := fmt.Sprintf("%s/%s", assessmentID, clusterID)
			mockStore.clusterInputs[key] = &model.AssessmentClusterSizingInput{
				AssessmentID:          assessmentID,
				ExternalClusterID:     clusterID,
				WorkerNodeCPU:         &workerCPU,
				HostedControlPlane:    &hosted,
				ControlPlaneCPU:       nil,
				ControlPlaneMemory:    nil,
				ControlPlaneNodeCount: nil,
			}

			resp, err := handler.GetAssessmentClusterRequirementsStoredInput(ctx, server.GetAssessmentClusterRequirementsStoredInputRequestObject{
				Id: assessmentID,
				Params: api.GetAssessmentClusterRequirementsStoredInputParams{
					ClusterId: clusterID,
				},
			})
			Expect(err).To(BeNil())
			successResp, ok := resp.(server.GetAssessmentClusterRequirementsStoredInput200JSONResponse)
			Expect(ok).To(BeTrue())
			Expect(successResp.ClusterId).To(Equal(clusterID))
			Expect(successResp.WorkerNodeCPU).ToNot(BeNil())
			Expect(*successResp.WorkerNodeCPU).To(Equal(16))
			Expect(successResp.ControlPlaneCPU).To(BeNil())
			Expect(successResp.ControlPlaneMemory).To(BeNil())
		})

		It("returns 404 when stored payload does not exist", func() {
			resp, err := handler.GetAssessmentClusterRequirementsStoredInput(ctx, server.GetAssessmentClusterRequirementsStoredInputRequestObject{
				Id: assessmentID,
				Params: api.GetAssessmentClusterRequirementsStoredInputParams{
					ClusterId: clusterID,
				},
			})
			Expect(err).To(BeNil())
			_, ok := resp.(server.GetAssessmentClusterRequirementsStoredInput404JSONResponse)
			Expect(ok).To(BeTrue())
		})

		It("returns 404 when assessment does not exist", func() {
			nonExistentID := uuid.New()

			resp, err := handler.GetAssessmentClusterRequirementsStoredInput(ctx, server.GetAssessmentClusterRequirementsStoredInputRequestObject{
				Id: nonExistentID,
				Params: api.GetAssessmentClusterRequirementsStoredInputParams{
					ClusterId: clusterID,
				},
			})
			Expect(err).To(BeNil())
			_, ok := resp.(server.GetAssessmentClusterRequirementsStoredInput404JSONResponse)
			Expect(ok).To(BeTrue())
		})

		It("returns 403 when user is not authorized for assessment", func() {
			otherUserAssessment := createTestAssessment(assessmentID, "other-user", user.Organization, clusterID)
			mockStore.assessments[assessmentID] = otherUserAssessment

			resp, err := handler.GetAssessmentClusterRequirementsStoredInput(ctx, server.GetAssessmentClusterRequirementsStoredInputRequestObject{
				Id: assessmentID,
				Params: api.GetAssessmentClusterRequirementsStoredInputParams{
					ClusterId: clusterID,
				},
			})
			Expect(err).To(BeNil())
			_, ok := resp.(server.GetAssessmentClusterRequirementsStoredInput403JSONResponse)
			Expect(ok).To(BeTrue())
		})
	})
})
