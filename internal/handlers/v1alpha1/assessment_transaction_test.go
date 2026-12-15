package v1alpha1_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"

	"github.com/google/uuid"
	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/api/client"
	"github.com/kubev2v/migration-planner/internal/api/server"
	"github.com/kubev2v/migration-planner/internal/auth"
	handlers "github.com/kubev2v/migration-planner/internal/handlers/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	storemodel "github.com/kubev2v/migration-planner/internal/store/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/riverqueue/river/rivertype"
)

const (
	transactionUploadFilename = "inventory.xlsx"
	transactionUploadJobID    = int64(42)
	assessmentsPath           = "/api/v2/assessments"
)

type assessmentTransactionHandlerStub struct {
	*assessmentV2ServiceStub
	draft     model.AssessmentTransaction
	form      mappers.TransactionCreateForm
	err       error
	list      func(*service.AssessmentTransactionFilter) []model.AssessmentTransaction
	commits   int
	rollbacks int
}

func (s *assessmentTransactionHandlerStub) CreateTransaction(_ context.Context, form mappers.TransactionCreateForm) (model.AssessmentTransaction, error) {
	s.form = form
	return s.draft, s.err
}

func (s *assessmentTransactionHandlerStub) GetTransaction(_ context.Context, assessmentID, transactionID uuid.UUID) (model.AssessmentTransaction, error) {
	Expect(assessmentID).To(Equal(s.draft.AssessmentID))
	Expect(transactionID).To(Equal(s.draft.ID))
	return s.draft, s.err
}

func (s *assessmentTransactionHandlerStub) ListTransactions(_ context.Context, filter *service.AssessmentTransactionFilter) ([]model.AssessmentTransaction, error) {
	return s.list(filter), s.err
}

func (s *assessmentTransactionHandlerStub) CommitTransaction(_ context.Context, assessmentID, transactionID uuid.UUID) error {
	Expect(assessmentID).To(Equal(s.draft.AssessmentID))
	Expect(transactionID).To(Equal(s.draft.ID))
	s.commits++
	return s.err
}

func (s *assessmentTransactionHandlerStub) RollbackTransaction(_ context.Context, assessmentID, transactionID uuid.UUID) error {
	Expect(assessmentID).To(Equal(s.draft.AssessmentID))
	Expect(transactionID).To(Equal(s.draft.ID))
	s.rollbacks++
	return s.err
}

type transactionJobsMock struct {
	service.JobServicer
	uploads    []storemodel.RVToolsJobArgs
	jobFilters []*service.JobFilter
	jobs       []mappers.JobForm
	enqueueErr error
}

func (s *transactionJobsMock) CreateRVToolsJob(_ context.Context, args storemodel.RVToolsJobArgs) (*api.Job, error) {
	s.uploads = append(s.uploads, args)
	if s.enqueueErr != nil {
		return nil, s.enqueueErr
	}
	return &api.Job{Id: transactionUploadJobID}, nil
}

func (s *transactionJobsMock) ListJobs(_ context.Context, filter *service.JobFilter) ([]mappers.JobForm, error) {
	s.jobFilters = append(s.jobFilters, filter)
	return s.jobs, nil
}

func transactionUploadRequest(method, path, name string, content []byte) *http.Request {
	GinkgoHelper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if name != "" {
		Expect(writer.WriteField("name", name)).To(Succeed())
	}
	part, err := writer.CreateFormFile("file", transactionUploadFilename)
	Expect(err).NotTo(HaveOccurred())
	_, err = part.Write(content)
	Expect(err).NotTo(HaveOccurred())
	Expect(writer.Close()).To(Succeed())

	request := httptest.NewRequest(method, path, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

var _ = Describe("assessment transaction handler", func() {
	var (
		assessments     *assessmentV2ServiceStub
		transactions    *assessmentTransactionHandlerStub
		user            auth.User
		jobService      *transactionJobsMock
		router          http.Handler
		transactionPath string
		uploadRoutes    map[string]struct{ method, path, name string }
	)
	xlsx := []byte{0x50, 0x4b, 0x03, 0x04}

	BeforeEach(func() {
		user = auth.User{Organization: "test-org", Username: "owner", FirstName: "Jane", LastName: "Doe"}
		assessment := &model.Assessment{
			ID:             uuid.New(),
			Name:           "rvtools-assessment",
			SourceType:     service.SourceTypeRvtools,
			OrgID:          user.Organization,
			Username:       user.Username,
			OwnerFirstName: &user.FirstName,
			OwnerLastName:  &user.LastName,
			MainInventory:  model.AssessmentInventory{Inventory: model.Inventory{Vcenter: &model.InventoryData{Vms: model.VMs{Total: 3}}}},
			SubsetInventories: []model.AssessmentInventory{
				{VCenterID: "vc-1"},
			},
		}
		assessments = &assessmentV2ServiceStub{assessment: assessment}
		transactions = &assessmentTransactionHandlerStub{
			assessmentV2ServiceStub: assessments,
			draft: model.AssessmentTransaction{
				ID:             uuid.New(),
				AssessmentID:   assessment.ID,
				AssessmentName: assessment.Name,
				OrgID:          assessment.OrgID,
				Username:       assessment.Username,
				OwnerFirstName: user.FirstName,
				OwnerLastName:  user.LastName,
			},
		}
		jobService = &transactionJobsMock{}
		assessmentPath := assessmentsPath + "/" + assessment.ID.String()
		transactionPath = assessmentPath + "/transactions/" + transactions.draft.ID.String()
		uploadRoutes = map[string]struct{ method, path, name string }{
			"create": {http.MethodPost, assessmentsPath + "/rvtools", assessment.Name},
			"start":  {http.MethodPut, assessmentPath, ""},
			"append": {http.MethodPut, transactionPath, ""},
		}
		router = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := handlers.NewServiceHandler(nil, transactions, jobService, nil, nil, nil, nil, nil)
			server.Handler(server.NewStrictHandler(h, nil)).
				ServeHTTP(w, r.WithContext(auth.NewTokenContext(r.Context(), user)))
		})
	})

	DescribeTable("checks assessment names with a bodyless HEAD response", func(name string, published, reserved bool, status int) {
		assessments.listAssessments = func(_ context.Context, filter *service.AssessmentFilter) ([]model.AssessmentSummary, error) {
			if published && filter.Name == name {
				return []model.AssessmentSummary{{Name: name}}, nil
			}
			return nil, nil
		}
		transactions.list = func(filter *service.AssessmentTransactionFilter) []model.AssessmentTransaction {
			if reserved && filter.AssessmentName == name {
				return []model.AssessmentTransaction{transactions.draft}
			}
			return nil
		}
		httpServer := httptest.NewServer(router)
		DeferCleanup(httpServer.Close)

		apiClient, err := client.NewClientWithResponses(httpServer.URL, client.WithHTTPClient(httpServer.Client()))
		Expect(err).NotTo(HaveOccurred())
		response, err := apiClient.CheckAssessmentNameWithResponse(context.Background(), &api.CheckAssessmentNameParams{Name: name})
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode()).To(Equal(status))
		Expect(response.Body).To(BeEmpty())
	},
		Entry("available", "rvtools-assessment", false, false, http.StatusOK),
		Entry("published", "rvtools-assessment", true, false, http.StatusConflict),
		Entry("reserved by a draft", "rvtools-assessment", false, true, http.StatusConflict),
		Entry("invalid", "invalid\\name", false, false, http.StatusBadRequest),
	)

	DescribeTable("rejects invalid files before enqueueing", func(operation string) {
		route := uploadRoutes[operation]
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, transactionUploadRequest(route.method, route.path, route.name, []byte("not an XLSX file")))

		Expect(recorder.Code).To(Equal(http.StatusBadRequest))
		Expect(jobService.uploads).To(BeEmpty())
		Expect(transactions.form.AssessmentID).To(Equal(uuid.Nil))
	},
		Entry("create", "create"),
		Entry("start update", "start"),
		Entry("append", "append"),
	)

	It("returns a conflict if the create name is already published", func() {
		route := uploadRoutes["create"]
		transactions.err = service.NewErrAssessmentDuplicateName(route.name)
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, transactionUploadRequest(route.method, route.path, route.name, xlsx))

		Expect(recorder.Code).To(Equal(http.StatusConflict))
		var response api.Error
		Expect(json.Unmarshal(recorder.Body.Bytes(), &response)).To(Succeed())
		Expect(response.Message).To(Equal(transactions.err.Error()))
	})

	It("returns forbidden when the caller cannot start an update", func() {
		route := uploadRoutes["start"]
		transactions.err = service.NewErrForbidden("assessment", transactions.draft.AssessmentID.String())
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, transactionUploadRequest(route.method, route.path, "", xlsx))

		Expect(recorder.Code).To(Equal(http.StatusForbidden))
		var response api.Error
		Expect(json.Unmarshal(recorder.Body.Bytes(), &response)).To(Succeed())
		Expect(response.Message).To(Equal(transactions.err.Error()))
	})

	Context("successful uploads", func() {
		BeforeEach(func() {
			GinkgoT().Setenv("TMPDIR", GinkgoT().TempDir())
		})

		It("queues the first create upload and returns the assessment, transaction, and job IDs", func() {
			jobService.jobs = []mappers.JobForm{{ID: transactionUploadJobID, Filename: transactionUploadFilename, State: rivertype.JobStateAvailable}}
			target := transactions.draft
			route := uploadRoutes["create"]
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, transactionUploadRequest(route.method, route.path, route.name, xlsx))

			Expect(recorder.Code).To(Equal(http.StatusAccepted), recorder.Body.String())
			Expect(jobService.uploads).To(HaveLen(1))
			args := jobService.uploads[0]
			Expect(args.TransactionID).To(Equal(target.ID))
			Expect(args.AssessmentID).To(Equal(target.AssessmentID))
			Expect(args.Filename).To(Equal(transactionUploadFilename))
			contents, err := os.ReadFile(args.File)
			Expect(err).NotTo(HaveOccurred())
			Expect(contents).To(Equal(xlsx))

			form := transactions.form
			Expect(form.AssessmentName).To(Equal(target.AssessmentName))
			Expect(form.OwnerFirstName).To(Equal(user.FirstName))
			Expect(form.OwnerLastName).To(Equal(user.LastName))
			Expect(form.Operation).To(Equal(model.AssessmentCreate.String()))
			Expect(form.AssessmentID).NotTo(Equal(uuid.Nil))
			Expect(form.AssessmentID).NotTo(Equal(target.AssessmentID))
			Expect(jobService.jobFilters).To(BeEmpty())
			Expect(recorder.Body.String()).To(MatchJSON(fmt.Sprintf(`{"assessment_id":"%s","tx_id":"%s","job_id":%d}`, target.AssessmentID, target.ID, transactionUploadJobID)))
			accepted, err := client.ParseCreateRVToolsAssessmentV2Response(recorder.Result())
			Expect(err).NotTo(HaveOccurred())
			Expect(accepted.JSON202).NotTo(BeNil())

			lookup := httptest.NewRecorder()
			lookupPath := fmt.Sprintf("%s/%s/transactions/%s", assessmentsPath, accepted.JSON202.AssessmentId, accepted.JSON202.TxId)
			router.ServeHTTP(lookup, httptest.NewRequest(http.MethodGet, lookupPath, nil))
			Expect(lookup.Code).To(Equal(http.StatusOK))
			Expect(jobService.jobFilters).To(ConsistOf(HaveField("TransactionID", HaveValue(Equal(target.ID)))))
			var response api.AssessmentTransaction
			Expect(json.Unmarshal(lookup.Body.Bytes(), &response)).To(Succeed())
			Expect(response.AssessmentId).To(Equal(target.AssessmentID))
			Expect(response.TxId).To(Equal(target.ID))
			Expect(response.Files).To(HaveValue(ConsistOf(
				And(HaveField("Filename", transactionUploadFilename), HaveField("Job.Id", accepted.JSON202.JobId), HaveField("Job.Status", api.JobStatusPending)),
			)))
		})

		It("queues the first update upload and returns the assessment, transaction, and job IDs", func() {
			target := transactions.draft
			route := uploadRoutes["start"]
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, transactionUploadRequest(route.method, route.path, route.name, xlsx))

			Expect(recorder.Code).To(Equal(http.StatusAccepted), recorder.Body.String())
			Expect(jobService.uploads).To(HaveLen(1))
			args := jobService.uploads[0]
			Expect(args.TransactionID).To(Equal(target.ID))
			Expect(args.AssessmentID).To(Equal(target.AssessmentID))
			Expect(args.Filename).To(Equal(transactionUploadFilename))
			contents, err := os.ReadFile(args.File)
			Expect(err).NotTo(HaveOccurred())
			Expect(contents).To(Equal(xlsx))

			form := transactions.form
			Expect(form.AssessmentName).To(Equal(target.AssessmentName))
			Expect(form.OwnerFirstName).To(Equal(user.FirstName))
			Expect(form.OwnerLastName).To(Equal(user.LastName))
			Expect(form.Operation).To(Equal(model.AssessmentUpdate.String()))
			Expect(form.AssessmentID).To(Equal(target.AssessmentID))
			Expect(jobService.jobFilters).To(BeEmpty())
			Expect(recorder.Body.String()).To(MatchJSON(fmt.Sprintf(`{"assessment_id":"%s","tx_id":"%s","job_id":%d}`, target.AssessmentID, target.ID, transactionUploadJobID)))
		})

		It("queues an additional file and returns the assessment, transaction, and job IDs", func() {
			target := transactions.draft
			route := uploadRoutes["append"]
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, transactionUploadRequest(route.method, route.path, route.name, xlsx))

			Expect(recorder.Code).To(Equal(http.StatusAccepted), recorder.Body.String())
			accepted, err := client.ParseUploadAssessmentTransactionFileResponse(recorder.Result())
			Expect(err).NotTo(HaveOccurred())
			Expect(accepted.JSON202).To(HaveValue(Equal(api.AssessmentTransactionUploadResponse{
				AssessmentId: target.AssessmentID,
				TxId:         target.ID,
				JobId:        transactionUploadJobID,
			})))
			Expect(jobService.uploads).To(HaveLen(1))
			args := jobService.uploads[0]
			Expect(args.TransactionID).To(Equal(target.ID))
			Expect(args.AssessmentID).To(Equal(target.AssessmentID))
			Expect(args.Filename).To(Equal(transactionUploadFilename))
			contents, err := os.ReadFile(args.File)
			Expect(err).NotTo(HaveOccurred())
			Expect(contents).To(Equal(xlsx))
			Expect(jobService.jobFilters).To(BeEmpty())
		})
	})

	It("returns the transaction IDs, filenames, and job statuses", func() {
		jobService.jobs = []mappers.JobForm{
			{ID: 1, Filename: "hosts.xlsx", State: rivertype.JobStateCompleted},
			{ID: 2, Filename: "disks.xlsx", State: rivertype.JobStateAvailable},
		}
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, transactionPath, nil))

		Expect(recorder.Code).To(Equal(http.StatusOK))
		Expect(jobService.jobFilters).To(ConsistOf(HaveField("TransactionID", HaveValue(Equal(transactions.draft.ID)))))
		var response api.AssessmentTransaction
		Expect(json.Unmarshal(recorder.Body.Bytes(), &response)).To(Succeed())
		Expect(response.AssessmentId).To(Equal(transactions.draft.AssessmentID))
		Expect(response.TxId).To(Equal(transactions.draft.ID))
		Expect(response.Files).To(HaveValue(ConsistOf(
			And(HaveField("Filename", "hosts.xlsx"), HaveField("Job.Status", api.JobStatusCompleted)),
			And(HaveField("Filename", "disks.xlsx"), HaveField("Job.Status", api.JobStatusPending)),
		)))
	})

	It("returns the published assessment after commit", func() {
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, transactionPath, nil))

		Expect(recorder.Code).To(Equal(http.StatusOK), recorder.Body.String())
		var response api.AssessmentV2
		Expect(json.Unmarshal(recorder.Body.Bytes(), &response)).To(Succeed())
		Expect(response.Data.Data.Vms.Total).To(Equal(3))
		Expect(response.Vcenters).To(ConsistOf(HaveField("Id", "vc-1")))
		Expect(transactions.commits).To(Equal(1))
	})

	It("returns an empty 204 after rollback", func() {
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, transactionPath, nil))

		Expect(recorder.Code).To(Equal(http.StatusNoContent))
		Expect(recorder.Body.String()).To(BeEmpty())
		Expect(transactions.rollbacks).To(Equal(1))
	})

	DescribeTable("maps transaction service errors to HTTP responses", func(method string, serviceErr error, status int) {
		transactions.err = serviceErr
		request := httptest.NewRequest(method, transactionPath, nil)
		if method == http.MethodPut {
			request = transactionUploadRequest(method, transactionPath, "", xlsx)
		}
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, request)

		Expect(recorder.Code).To(Equal(status))
		var response api.Error
		Expect(json.Unmarshal(recorder.Body.Bytes(), &response)).To(Succeed())
		Expect(response.Message).To(Equal(serviceErr.Error()))
	},
		Entry("get forbidden", http.MethodGet, service.NewErrForbidden("transaction", "draft"), http.StatusForbidden),
		Entry("get missing", http.MethodGet, service.NewErrTransactionNotFound(uuid.Nil), http.StatusNotFound),
		Entry("append forbidden", http.MethodPut, service.NewErrForbidden("transaction", "draft"), http.StatusForbidden),
		Entry("append missing", http.MethodPut, service.NewErrTransactionNotFound(uuid.Nil), http.StatusNotFound),
		Entry("commit empty", http.MethodPost, service.NewErrInvalidRequest("cannot commit empty transaction"), http.StatusBadRequest),
		Entry("commit conflict", http.MethodPost, service.NewErrAssessmentDuplicateName("rvtools-assessment"), http.StatusConflict),
		Entry("commit forbidden", http.MethodPost, service.NewErrForbidden("transaction", "draft"), http.StatusForbidden),
		Entry("commit missing", http.MethodPost, service.NewErrTransactionNotFound(uuid.Nil), http.StatusNotFound),
		Entry("rollback forbidden", http.MethodDelete, service.NewErrForbidden("transaction", "draft"), http.StatusForbidden),
		Entry("rollback missing", http.MethodDelete, service.NewErrTransactionNotFound(uuid.Nil), http.StatusNotFound),
	)
})
