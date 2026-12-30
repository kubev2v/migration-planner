package duckdb_parser

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/kubev2v/migration-planner/pkg/store"
)

var stmtRegex = regexp.MustCompile(`(?s)(CREATE|INSERT|UPDATE|DROP|ALTER|WITH|INSTALL|LOAD|ATTACH|DETACH|DELETE|BEGIN TRANSACTION|COMMIT).*?;`)

// criticalStmtPatterns defines patterns for statements that must succeed.
// If any of these fail, the ingestion should fail immediately.
var criticalStmtPatterns = []string{
	"INSTALL ",                // Extension installation must succeed
	"LOAD ",                   // Extension loading must succeed
	"CREATE TABLE vinfo",      // Main VM data table creation must succeed
	"WITH metadata AS (",      // Metadata ingestion must succeed
	"INSERT INTO vm_metadata", // Metadata persistence must succeed
	"CREATE OR REPLACE TEMP TABLE SQLITE_STORAGE_",
	"CREATE OR REPLACE TEMP TABLE RVTOOLS_MULTIPATH_",
	"BEGIN TRANSACTION",
}

// isCriticalStatement checks if a statement matches any critical pattern.
func isCriticalStatement(stmt string) bool {
	upperStmt := strings.ToUpper(strings.TrimSpace(stmt))
	for _, pattern := range criticalStmtPatterns {
		if strings.HasPrefix(upperStmt, strings.ToUpper(pattern)) {
			return true
		}
	}
	return false
}

// IngestRvTools ingests data from an RVTools Excel file, runs VM validation if a validator
// is configured, and validates the schema for required tables/columns.
// Returns a ValidationResult with errors (fatal) and warnings (non-fatal).
// If ValidationResult.HasErrors() is true, the inventory cannot be built.
func (p *Parser) IngestRvTools(ctx context.Context, excelFile string) (ValidationResult, error) {
	metadata, err := readRVToolsMetadata(ctx, excelFile)
	if err != nil {
		return ValidationResult{}, fmt.Errorf("reading RVTools metadata: %w", &XLSXError{Cause: err})
	}
	var args []any
	if len(metadata) > 0 {
		data, err := json.Marshal(metadata)
		if err != nil {
			return ValidationResult{}, fmt.Errorf("encoding RVTools metadata: %w", err)
		}
		args = []any{string(data)}
	}

	query, err := p.builder.IngestRvtoolsQuery(excelFile, len(metadata) > 0)
	if err != nil {
		return ValidationResult{}, fmt.Errorf("building rvtools ingestion query: %w", err)
	}
	validation, err := p.prepareIngestionValidation(ctx, "rvtools", excelFile)
	if err != nil {
		return ValidationResult{}, err
	}
	if err := p.executeStatements(ctx, query, args...); err != nil {
		return ValidationResult{}, fmt.Errorf("ingesting rvtools data: %w", &XLSXError{Cause: err})
	}
	// Validate schema against vinfo_raw (unfiltered RVTools data) for granular error reporting
	result, err := validation.Validate(ctx, "vinfo_raw")

	// Drop vinfo_raw now that validation is complete
	if dropErr := p.dropVinfoRaw(ctx); dropErr != nil {
		return result, fmt.Errorf("dropping vinfo_raw: %w", dropErr)
	}
	if err != nil {
		return result, err
	}
	if result.HasErrors() {
		return result, result.Error()
	}

	// RVTools may omit the sharing mode.
	if err := p.populateSharedDisks(ctx); err != nil {
		return result, fmt.Errorf("populating shared disks: %w", err)
	}
	if err := p.populateComplexity(ctx); err != nil {
		return result, fmt.Errorf("populating complexity: %w", err)
	}
	if err := p.validateVMs(ctx); err != nil {
		return result, fmt.Errorf("validating VMs: %w", err)
	}

	return result, nil
}

// IngestSqlite ingests data from a forklift SQLite database, runs VM validation if a validator
// is configured, and validates the schema for required tables/columns.
// Returns a ValidationResult with errors (fatal) and warnings (non-fatal).
// If ValidationResult.HasErrors() is true, the inventory cannot be built.
func (p *Parser) IngestSqlite(ctx context.Context, sqliteFile string) (result ValidationResult, err error) {
	defer func() {
		p.cleanupSqliteImport(ctx, err)
	}()
	query, err := p.builder.IngestSqliteQuery(sqliteFile)
	if err != nil {
		return ValidationResult{}, fmt.Errorf("building sqlite ingestion query: %w", err)
	}
	validation, err := p.prepareIngestionValidation(ctx, "sqlite", sqliteFile)
	if err != nil {
		return ValidationResult{}, err
	}
	if err := p.executeStatements(ctx, query); err != nil {
		return ValidationResult{}, fmt.Errorf("ingesting sqlite data: %w", err)
	}
	// Validate schema against vinfo (SQLite inserts directly into vinfo, no vinfo_raw)
	result, err = validation.Validate(ctx, "vinfo")
	if err != nil {
		return result, err
	}

	// Only run post-ingestion steps if schema is valid (we have VMs to process)
	if result.IsValid() {
		if err := p.populateComplexity(ctx); err != nil {
			return result, fmt.Errorf("populating complexity: %w", err)
		}
		if err := p.validateVMs(ctx); err != nil {
			return result, fmt.Errorf("validating VMs: %w", err)
		}
	}

	return result, nil
}

func (p *Parser) cleanupSqliteImport(ctx context.Context, importErr error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if importErr != nil {
		if _, err := p.db.ExecContext(ctx, "DETACH DATABASE IF EXISTS src"); err != nil {
			zap.S().Warnw("detaching SQLite source after failed import", "error", err)
		}
	}
}

// dropVinfoRaw drops the temporary vinfo_raw table used during RVTools ingestion.
// This table holds unfiltered data from the Excel file and is only needed for validation.
func (p *Parser) dropVinfoRaw(ctx context.Context) error {
	_, err := p.db.ExecContext(ctx, "DROP TABLE IF EXISTS vinfo_raw")
	return err
}

// executeStatements executes a multi-statement SQL string.
// Critical statements must succeed or an error is returned.
// Non-critical statements (INSERT for optional sheets, ALTER for optional columns) are logged but don't fail.
func (p *Parser) executeStatements(ctx context.Context, query string, args ...any) (err error) {
	db, release, err := store.AcquireConnection(ctx, p.db)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()

	_, enclosingTransaction := db.(*sql.Tx)
	var txOpen bool
	defer func() {
		if !txOpen || enclosingTransaction {
			return
		}
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, rollbackErr := db.ExecContext(rollbackCtx, "ROLLBACK")
		if rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("rolling back storage inventory: %w", rollbackErr))
		}
	}()

	stmts := stmtRegex.FindAllString(query, -1)
	for _, stmt := range stmts {
		stmt = strings.TrimSpace(stmt)
		// An enclosing database transaction already owns the write boundary.
		if enclosingTransaction && stmt == "BEGIN TRANSACTION;" {
			txOpen = true
			continue
		}
		if enclosingTransaction && stmt == "COMMIT;" {
			txOpen = false
			continue
		}

		var stmtArgs []any
		if strings.HasPrefix(stmt, "WITH metadata AS (") {
			stmtArgs = args
		}
		_, execErr := db.ExecContext(ctx, stmt, stmtArgs...)
		if execErr != nil {
			if txOpen || isCriticalStatement(stmt) {
				return execErr
			}
			// Optional sheets and columns can be absent.
			zap.S().Debugw("non-critical statement failed", "error", execErr)
			continue
		}
		switch stmt {
		case "BEGIN TRANSACTION;":
			txOpen = true
		case "COMMIT;":
			txOpen = false
		}
	}
	return nil
}

// populateComplexity computes and stores per-VM migration complexity based on OS type and disk size.
func (p *Parser) populateComplexity(ctx context.Context) error {
	query, err := p.builder.PopulateComplexityQuery()
	if err != nil {
		return fmt.Errorf("building complexity query: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("executing complexity query: %w", err)
	}
	return nil
}

// validateVMs runs the configured VM validator (e.g., OPA) to populate the concerns table.
func (p *Parser) validateVMs(ctx context.Context) error {
	if p.validator == nil {
		return nil
	}

	vms, err := p.VMs(ctx, Filters{}, Options{})
	if err != nil {
		return fmt.Errorf("getting VMs for validation: %w", err)
	}

	builder := NewConcernValuesBuilder()
	for _, vm := range vms {
		concerns, err := p.validator.Validate(ctx, vm)
		if err != nil {
			zap.S().Warnw("validation failed for VM", "vm_id", vm.ID, "error", err)
			continue
		}
		builder.Append(vm.ID, concerns...)
	}

	return InsertConcerns(ctx, p.db, builder)
}
