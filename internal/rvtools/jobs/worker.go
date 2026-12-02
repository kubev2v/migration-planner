package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	_ "github.com/marcboeker/go-duckdb/v2" // DuckDB driver
	"github.com/riverqueue/river"

	"github.com/kubev2v/migration-planner/internal/auth"
	svcmodel "github.com/kubev2v/migration-planner/internal/model"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/duckdb_parser"
	"github.com/kubev2v/migration-planner/pkg/log"
	pkgstore "github.com/kubev2v/migration-planner/pkg/store"
)

type RVToolsWorker struct {
	river.WorkerDefaults[model.RVToolsJobArgs]
	store         store.Store
	assessmentSvc service.AssessmentServicer
	validator     duckdb_parser.Validator
}

func NewRVToolsWorker(store store.Store, assessmentSvc service.AssessmentServicer, validator duckdb_parser.Validator) *RVToolsWorker {
	return &RVToolsWorker{
		store:         store,
		assessmentSvc: assessmentSvc,
		validator:     validator,
	}
}

// Work processes an RVTools assessment job.
func (w *RVToolsWorker) Work(ctx context.Context, job *river.Job[model.RVToolsJobArgs]) error {
	logger := log.NewDebugLogger("rvtools_worker").
		WithContext(ctx).
		Operation("process_rvtools_job").
		WithParam("job_id", job.ID).
		WithString("assessment_name", job.Args.Name).
		Build()

	logger.Step("job_started").Log()

	// Create per-job DuckDB instance for isolation
	parser, duckDB, err := w.createParser()
	if err != nil {
		return w.failJob(ctx, logger, job.ID, "create_parser", &duckdb_parser.RVToolsProcessingError{
			Stage: duckdb_parser.RVToolsStageInitialization,
			Cause: err,
		}, "Could not start processing the RVTools file")
	}
	defer func() {
		_ = duckDB.Close()
		_ = os.Remove(job.Args.File)
	}()

	// Update status to parsing
	if err := w.updateJobStatus(ctx, job.ID, model.JobStatusParsing, "", nil); err != nil {
		logger.Error(err).WithString("step", "update_parsing_status").Log()
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	result, err := w.parseFile(ctx, parser, job.Args.File, logger)
	if err != nil {
		return w.failJob(ctx, logger, job.ID, "parse_files", &duckdb_parser.RVToolsProcessingError{
			Stage:    duckdb_parser.RVToolsStageParsing,
			Filename: job.Args.File,
			Cause:    err,
		}, duckdb_parser.RVToolsFailureMessage)
	}
	if err := parser.Cleanup(); err != nil {
		return w.failJob(ctx, logger, job.ID, "cleanup", &duckdb_parser.RVToolsProcessingError{
			Stage:    duckdb_parser.RVToolsStageCleanup,
			Filename: job.Args.File,
			Cause:    err,
		}, duckdb_parser.RVToolsFailureMessage)
	}

	// Check for cancellation before creating assessment
	if err := ctx.Err(); err != nil {
		logger.Error(err).WithString("step", "pre_create_assessment_cancelled").Log()
		return err
	}

	inventoryName := job.Args.Filename

	switch job.Args.OperationType {
	case model.CreateOperationType:
		logger.Step("creating_assessment").Log()
		assessmentID := uuid.New()

		assessmentInv := svcmodel.NewAssessmentInventory(
			uuid.New(), assessmentID, inventoryName,
			svcmodel.InventoryVersionV2, false, *result,
		)

		// The initial aggregate is the same inventory as its first vCenter subset.
		subsetInv := assessmentInv
		subsetInv.ID = uuid.New()
		subsetInv.IsSubset = true

		createForm := mappers.AssessmentCreateForm{
			ID:                assessmentID,
			Name:              job.Args.Name,
			OrgID:             job.Args.OrgID,
			Username:          job.Args.Username,
			SourceType:        "rvtools",
			MainInventory:     assessmentInv,
			SubsetInventories: []svcmodel.AssessmentInventory{subsetInv},
		}
		if job.Args.FirstName != "" {
			createForm.OwnerFirstName = &job.Args.FirstName
		}
		if job.Args.LastName != "" {
			createForm.OwnerLastName = &job.Args.LastName
		}

		svcCtx := auth.NewTokenContext(ctx, auth.User{
			Username:     job.Args.Username,
			Organization: job.Args.OrgID,
		})
		createdAssessment, err := w.assessmentSvc.CreateAssessment(svcCtx, createForm)
		if err != nil {
			return w.failJob(ctx, logger, job.ID, "create_assessment", err, "failed to create assessment")
		}

		if err := w.updateJobStatus(ctx, job.ID, model.JobStatusCompleted, "", &createdAssessment.ID); err != nil {
			logger.Error(err).WithString("step", "update_completed_status").Log()
		}

		logger.Success().
			WithUUID("assessment_id", createdAssessment.ID).
			WithString("assessment_name", createdAssessment.Name).
			Log()
	case model.UpdateOperationType:
		// Add the new file as a subset inventory to the existing assessment. If a subset
		// with the same vCenter ID already exists, update it in place. Then re-aggregate
		// all subsets into the main inventory (is_subset=false) and persist everything
		// in a single transaction.
		// Assessment itself is updated to update the "update_at" field.
		logger.Step("updating_assessment").Log()

		subsetInv := svcmodel.NewAssessmentInventory(
			uuid.New(), job.Args.AssessmentID, inventoryName,
			svcmodel.InventoryVersionV2, true, *result,
		)

		assessment, err := w.store.Assessment().Get(ctx, job.Args.AssessmentID)
		if err != nil {
			return w.failJob(ctx, logger, job.ID, "get_assessment", err, "failed to get assessment")
		}

		for _, existing := range assessment.SubsetInventories {
			if existing.IsSubset && existing.VCenterID == subsetInv.VCenterID {
				subsetInv.ID = existing.ID
				break
			}
		}

		txCtx, err := w.store.NewTransactionContext(ctx)
		if err != nil {
			return w.failJob(ctx, logger, job.ID, "begin_transaction", err, "failed to begin transaction")
		}
		defer func() {
			_, _ = store.Rollback(txCtx)
		}()

		if err := w.store.Assessment().UpsertInventories(txCtx, subsetInv); err != nil {
			return w.failJob(ctx, logger, job.ID, "upsert_subset_inventory", err, "failed to upsert subset inventory")
		}

		svcCtx := auth.NewTokenContext(txCtx, auth.User{
			Username:     job.Args.Username,
			Organization: job.Args.OrgID,
		})

		mainInv, err := w.assessmentSvc.AggregateInventories(svcCtx, job.Args.AssessmentID)
		if err != nil {
			return w.failJob(ctx, logger, job.ID, "aggregate_inventories", err, "failed to aggregate inventories")
		}

		if err := w.store.Assessment().UpsertInventories(txCtx, mainInv); err != nil {
			return w.failJob(ctx, logger, job.ID, "upsert_main_inventory", err, "failed to upsert main inventory")
		}

		if _, err := w.store.Assessment().Update(txCtx, job.Args.AssessmentID, &assessment.Name, nil); err != nil {
			return w.failJob(ctx, logger, job.ID, "update_assessment_timestamp", err, "failed to update assessment")
		}

		if _, err := store.Commit(txCtx); err != nil {
			return w.failJob(ctx, logger, job.ID, "commit_transaction", err, "failed to commit transaction")
		}

		if err := w.updateJobStatus(ctx, job.ID, model.JobStatusCompleted, "", &job.Args.AssessmentID); err != nil {
			logger.Error(err).WithString("step", "update_completed_status").Log()
		}

		logger.Success().
			WithUUID("assessment_id", job.Args.AssessmentID).
			Log()
	default:
		return w.failJob(ctx, logger, job.ID, "parse_files", fmt.Errorf("invalid operation type"), "invalid operation type")
	}

	return nil
}

func (w *RVToolsWorker) Timeout(_ *river.Job[model.RVToolsJobArgs]) time.Duration {
	return 10 * time.Minute
}

// createParser creates a new per-job DuckDB instance and parser.
// The caller is responsible for closing the returned *sql.DB when done.
func (w *RVToolsWorker) createParser() (*duckdb_parser.Parser, *sql.DB, error) {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, nil, fmt.Errorf("opening duckdb: %w", err)
	}
	extensionDir := "/tmp/duckdb_extensions"
	if _, err := db.Exec(fmt.Sprintf("SET extension_directory='%s';", extensionDir)); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("setting duckdb extension directory: %w", err)
	}
	if _, err := db.Exec("SET memory_limit='1GB';"); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("setting duckdb memory limit: %w", err)
	}
	qi := pkgstore.NewQueryInterceptor(db)
	parser := duckdb_parser.New(qi, w.validator)
	if err := parser.Init(); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("initializing duckdb schema: %w", err)
	}
	return parser, db, nil
}

// failJob logs an error, updates job status to failed, and returns the error.
func (w *RVToolsWorker) failJob(ctx context.Context, logger *log.OperationTracer, jobID int64, step string, err error, errMsg string) error {
	message := errMsg
	entry := logger.Error(err).WithString("step", step)
	var processing *duckdb_parser.RVToolsProcessingError
	var validation *duckdb_parser.SchemaValidationError
	var workbook *duckdb_parser.XLSXError

	switch {
	case errors.As(err, &processing) && processing.Stage != duckdb_parser.RVToolsStageParsing:
		// Initialization and cleanup keep the caller's safe message.
	case errors.As(err, &validation):
		if text := validation.Error(); text != "" {
			message = text
		}
		entry.WithParam("validation_errors", validation.Result.Errors)
	case errors.As(err, &workbook):
		message = workbook.Error()
		entry.WithString("cause", fmt.Sprint(workbook.Cause))
	}

	var duplicate *service.ErrDuplicateKey
	if step == "create_assessment" && errors.As(err, &duplicate) {
		message = duplicate.Error()
	}

	entry.Log()
	if updateErr := w.updateJobStatus(ctx, jobID, model.JobStatusFailed, message, nil); updateErr != nil {
		logger.Error(updateErr).WithString("step", "update_failed_status").Log()
	}
	return err
}

func (w *RVToolsWorker) parseFile(ctx context.Context, parser *duckdb_parser.Parser, filepath string, logger *log.OperationTracer) (*svcmodel.Inventory, error) {
	// Ingest RVTools file using duckdb_parser
	validationResult, err := parser.IngestRvTools(ctx, filepath)
	if err != nil {
		return nil, err
	}

	// Log any warnings
	for _, warning := range validationResult.Warnings {
		logger.Step("validation_warning").WithString("code", warning.Code).WithString("message", warning.Message).Log()
	}

	// Build inventory from parsed data
	logger.Step("building_inventory").Log()
	inv, err := parser.BuildInventory(ctx, nil)
	if err != nil {
		return nil, err
	}

	return mappers.InventoryFromDuckDB(inv), nil
}

// updateJobStatus updates the job's metadata with the current status using job store.
func (w *RVToolsWorker) updateJobStatus(ctx context.Context, jobID int64, status, errorMsg string, assessmentID *uuid.UUID) error {
	metadata := model.RVToolsJobMetadata{
		Status:       status,
		Error:        errorMsg,
		AssessmentID: assessmentID,
	}

	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("marshaling metadata: %w", err)
	}

	return w.store.Job().UpdateMetadata(ctx, jobID, metadataJSON)
}
