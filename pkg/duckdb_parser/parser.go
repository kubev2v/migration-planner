package duckdb_parser

import (
	"context"
	"fmt"
	"sync"

	"github.com/kubev2v/migration-planner/pkg/duckdb_parser/models"
	"github.com/kubev2v/migration-planner/pkg/store"
)

// Validator interface for OPA validation.
// Returns slice of concerns (a VM can have multiple).
type Validator interface {
	Validate(ctx context.Context, vm models.VM) ([]models.Concern, error)
}

// Parser provides methods for parsing and querying VMware inventory data.
type Parser struct {
	db               store.QueryInterceptor
	builder          *QueryBuilder
	validator        Validator
	storageSchemaMu  sync.Mutex
	storageSchema    *inventoryStorageSchema
	storageSourcesMu sync.Mutex
	storageSources   *storageTableSources
}

// New creates a new Parser with optional validator.
func New(db store.QueryInterceptor, validator Validator) *Parser {
	return &Parser{
		db:        db,
		builder:   NewBuilder(),
		validator: validator,
	}
}

// Init creates the database schema.
func (p *Parser) Init() error {
	if err := p.createSchema(); err != nil {
		return fmt.Errorf("creating schema: %w", err)
	}

	p.storageSchemaMu.Lock()
	p.storageSchema = &inventoryStorageSchema{
		datastoreColumns: datastoreColumns{arrays: true, container: true},
		hostSource:       true,
		hostMultipath:    true,
	}
	p.storageSchemaMu.Unlock()

	p.storageSourcesMu.Lock()
	p.storageSources = nil
	p.storageSourcesMu.Unlock()
	return nil
}

func (p *Parser) Cleanup() error {
	q, err := p.builder.CleanupQuery()
	if err != nil {
		return fmt.Errorf("building cleanup query: %w", err)
	}
	_, err = p.db.ExecContext(context.Background(), q)
	if err != nil {
		return fmt.Errorf("cleaning up tables: %w", err)
	}
	return nil
}

func (p *Parser) createSchema() error {
	q, err := p.builder.CreateSchemaQuery()
	if err != nil {
		return err
	}
	// Use background context for schema creation (not transactional)
	_, err = p.db.ExecContext(context.Background(), q)
	return err
}

type datastoreColumns struct {
	arrays    bool
	container bool
}

type inventoryStorageSchema struct {
	datastoreColumns
	hostSource    bool
	hostMultipath bool
}

func (p *Parser) inventoryStorageSchema(ctx context.Context) (inventoryStorageSchema, error) {
	p.storageSchemaMu.Lock()
	defer p.storageSchemaMu.Unlock()

	if p.storageSchema != nil {
		return *p.storageSchema, nil
	}

	// Read-only historical collections cannot run Init; resolve their projection once.
	rows, err := p.db.QueryContext(ctx, `SELECT table_name, column_name FROM information_schema.columns
        WHERE table_catalog = current_database() AND table_schema = 'main'
          AND ((table_name = 'vdatastore' AND column_name IN ('Storage Arrays', 'Storage Container ID'))
               OR (table_name = 'vhost' AND column_name = 'VI SDK UUID')
               OR (table_name IN ('vhostmultipath', 'vhostpath', 'vhostnvme') AND column_name = 'Host ID'))`)
	if err != nil {
		return inventoryStorageSchema{}, fmt.Errorf("reading inventory storage schema: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var schema inventoryStorageSchema
	for rows.Next() {
		var table, column string
		err = rows.Scan(&table, &column)
		if err != nil {
			return inventoryStorageSchema{}, fmt.Errorf("scanning inventory storage schema: %w", err)
		}
		switch table {
		case "vhost":
			schema.hostSource = true
		case "vdatastore":
			switch column {
			case "Storage Arrays":
				schema.arrays = true
			case "Storage Container ID":
				schema.container = true
			}
		default:
			schema.hostMultipath = true
		}
	}
	err = rows.Err()
	if err != nil {
		return inventoryStorageSchema{}, fmt.Errorf("reading inventory storage schema: %w", err)
	}
	p.storageSchema = &schema
	return schema, nil
}

// storageCapabilities resolves the storage table sources once per Parser;
// read-only legacy collections cannot run Init, so their projection is
// discovered on first read and reused. Lookup errors are never cached.
func (p *Parser) storageCapabilities(ctx context.Context) (storageTableSources, error) {
	p.storageSourcesMu.Lock()
	defer p.storageSourcesMu.Unlock()

	if p.storageSources != nil {
		return *p.storageSources, nil
	}

	tables, err := storageTables(ctx, p.db)
	if err != nil {
		return storageTableSources{}, err
	}
	p.storageSources = &tables
	return tables, nil
}
