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
	store          store.Store
	transactionSvc service.AssessmentTransactionServicer
	validator      duckdb_parser.Validator
}

func NewRVToolsWorker(store store.Store, transactionSvc service.AssessmentTransactionServicer, validator duckdb_parser.Validator) *RVToolsWorker {
	return &RVToolsWorker{
		store:          store,
		transactionSvc: transactionSvc,
		validator:      validator,
	}
}

// Work processes an RVTools assessment job.
func (w *RVToolsWorker) Work(ctx context.Context, job *river.Job[model.RVToolsJobArgs]) error {
	logger := log.NewDebugLogger("rvtools_worker").
		WithContext(ctx).
		Operation("process_rvtools_job").
		WithParam("job_id", job.ID).
		WithUUID("transaction_id", job.Args.TransactionID).
		Build()

	logger.Step("job_started").Log()

	defer func() {
		_ = os.Remove(job.Args.File)
	}()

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

	// Check for cancellation before staging the inventory.
	if err := ctx.Err(); err != nil {
		logger.Step("cancelled_before_staging_inventory").WithParam("job_id", job.ID).Log()
		return err
	}

	inv := svcmodel.NewAssessmentInventory(uuid.New(), job.Args.AssessmentID, job.Args.Filename, svcmodel.InventoryVersionV2, true, *result)
	uploadCtx := auth.NewTokenContext(ctx, auth.User{
		Organization: job.Args.OrgID,
		Username:     job.Args.Username,
	})
	if err := w.transactionSvc.UpsertTransaction(uploadCtx,
		job.Args.AssessmentID,
		job.Args.TransactionID,
		inv,
	); err != nil {
		if errors.As(err, &service.ErrResourceNotFound{}) {
			// transaction has cancelled or expired. semantically mark job as finished successfully.
			return nil
		}
		return err
	}

	logger.Success().
		WithParam("job_id", job.ID).
		WithUUID("transaction_id", job.Args.TransactionID).
		WithUUID("assessment_id", job.Args.AssessmentID).
		WithString("vcenter_id", inv.VCenterID).
		Log()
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
	entry := logger.Error(err).WithString("step", step).WithParam("job_id", jobID)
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
