package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/log"
	"github.com/riverqueue/river"
)

type JobServicer interface {
	CreateRVToolsJob(ctx context.Context, args model.RVToolsJobArgs) (*v1alpha1.Job, error)
	ListJobs(ctx context.Context, filter *JobFilter) ([]mappers.JobForm, error)
	GetJob(ctx context.Context, jobID int64, orgID, username string) (*v1alpha1.Job, error)
	CancelJob(ctx context.Context, jobID int64, orgID, username string) (*v1alpha1.Job, error)
}

type JobService struct {
	riverClient *river.Client[pgx.Tx]
	jobStore    store.Job
	queue       string
	logger      *log.StructuredLogger
}

func NewJobService(s store.Store, riverClient *river.Client[pgx.Tx], queue string) *JobService {
	return &JobService{
		riverClient: riverClient,
		jobStore:    s.Job(),
		queue:       queue,
		logger:      log.NewDebugLogger("job_service"),
	}
}

func (s *JobService) CreateRVToolsJob(ctx context.Context, args model.RVToolsJobArgs) (*v1alpha1.Job, error) {
	// TODO: Return mappers jobs from CreateRVToolsJob, GetJob, and CancelJob and map them to API jobs in the handlers.
	// We can use the JobForm as the jobs domain model
	logger := s.logger.WithContext(ctx)
	tracer := logger.Operation("create_rvtools_job").
		WithString("org_id", args.OrgID).
		WithString("username", args.Username).
		WithUUID("transaction_id", args.TransactionID).
		Build()

	insertedJob, err := s.riverClient.Insert(ctx, args, &river.InsertOpts{Queue: s.queue, MaxAttempts: 1})
	if err != nil {
		tracer.Error(err).Log()
		return nil, fmt.Errorf("inserting job: %w", err)
	}

	tracer.Success().WithParam("job_id", insertedJob.Job.ID).WithUUID("transaction_id", args.TransactionID).Log()

	jobForm := mappers.JobForm{
		ID:       insertedJob.Job.ID,
		State:    insertedJob.Job.State,
		Metadata: model.RVToolsJobMetadata{},
		Filename: args.Filename,
	}
	return jobForm.ToAPIJob(), nil
}

func (s *JobService) ListJobs(ctx context.Context, filter *JobFilter) ([]mappers.JobForm, error) {
	storeFilter := store.NewJobQueryFilter()
	if filter != nil && filter.TransactionID != nil {
		storeFilter.WithTransactionID(*filter.TransactionID)
	}

	rows, err := s.jobStore.List(ctx, storeFilter)
	if err != nil {
		return nil, err
	}

	jobs := make([]mappers.JobForm, len(rows))
	for i := range rows {
		row := &rows[i]
		var args model.RVToolsJobArgs
		if err := json.Unmarshal(row.ArgsJSON, &args); err != nil {
			return nil, fmt.Errorf("parsing job %d args: %w", row.ID, err)
		}
		jobs[i] = *jobFromRow(row, args.Filename)
	}
	return jobs, nil
}

func (s *JobService) GetJob(ctx context.Context, jobID int64, orgID, username string) (*v1alpha1.Job, error) {
	logger := s.logger.WithContext(ctx)
	tracer := logger.Operation("get_job").
		WithParam("job_id", jobID).
		Build()

	jobRow, err := s.jobStore.Get(ctx, jobID)
	if err != nil {
		if errors.Is(err, store.ErrRecordNotFound) {
			return nil, NewErrJobNotFound(jobID)
		}
		tracer.Error(err).Log()
		return nil, fmt.Errorf("querying job: %w", err)
	}

	var args model.RVToolsJobArgs
	if err := json.Unmarshal(jobRow.ArgsJSON, &args); err != nil {
		tracer.Error(err).Log()
		return nil, fmt.Errorf("parsing job args: %w", err)
	}

	if args.OrgID != orgID || args.Username != username {
		return nil, NewErrJobForbidden(jobID)
	}

	job := jobFromRow(jobRow, args.Filename).ToAPIJob()
	tracer.Success().WithString("status", string(job.Status)).Log()

	return job, nil
}

func (s *JobService) CancelJob(ctx context.Context, jobID int64, orgID, username string) (*v1alpha1.Job, error) {
	logger := s.logger.WithContext(ctx)
	tracer := logger.Operation("cancel_job").
		WithParam("job_id", jobID).
		Build()

	job, err := s.GetJob(ctx, jobID, orgID, username)
	if err != nil {
		return nil, err
	}

	if job.Status == v1alpha1.JobStatusCompleted || job.Status == v1alpha1.JobStatusFailed || job.Status == v1alpha1.JobStatusCancelled {
		return job, nil
	}

	_, err = s.riverClient.JobCancel(ctx, jobID)
	if err != nil {
		tracer.Error(err).Log()
		return nil, fmt.Errorf("cancelling job: %w", err)
	}

	metadata := model.RVToolsJobMetadata{
		Status: model.JobStatusCancelled,
	}
	metadataJSON, _ := json.Marshal(metadata)

	if err := s.jobStore.UpdateMetadata(ctx, jobID, metadataJSON); err != nil {
		tracer.Error(err).WithString("step", "update_metadata").Log()
	}

	tracer.Success().Log()

	return s.GetJob(ctx, jobID, orgID, username)
}

func jobFromRow(row *store.JobRow, filename string) *mappers.JobForm {
	var metadata model.RVToolsJobMetadata
	if len(row.MetadataJSON) > 0 {
		_ = json.Unmarshal(row.MetadataJSON, &metadata)
	}
	return &mappers.JobForm{ID: row.ID, State: row.State, Metadata: metadata, Filename: filename}
}

type JobFilter struct {
	TransactionID *uuid.UUID
}

func NewJobFilter() *JobFilter {
	return &JobFilter{}
}

func (f *JobFilter) WithTransactionID(transactionID uuid.UUID) *JobFilter {
	f.TransactionID = &transactionID
	return f
}
