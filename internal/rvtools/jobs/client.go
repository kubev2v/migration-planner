package jobs

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/kubev2v/migration-planner/internal/config"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/pkg/opa"
)

const assessmentTransactionsMaintenanceQueue = "assessment-transactions-maintenance"

type Client struct {
	RiverClient *river.Client[pgx.Tx]
	Pool        *pgxpool.Pool
	Queue       string
	Worker      *RVToolsWorker
}

type deleteExpiredTransactionsArgs struct{}

func NewClient(pool *pgxpool.Pool, s store.Store, transactionSvc service.AssessmentTransactionServicer, opaValidator *opa.Validator) (*Client, error) {
	worker := NewRVToolsWorker(s, transactionSvc, opaValidator)

	workers := river.NewWorkers()
	river.AddWorker(workers, worker)
	river.AddWorker(workers, &deleteExpiredTransactionsWorker{transactions: s.Transaction()})

	queue := podQueueName()

	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{
			queue:                                  {MaxWorkers: 5, FetchPollInterval: time.Second},
			assessmentTransactionsMaintenanceQueue: {MaxWorkers: 1},
		},
		Workers: workers,
		PeriodicJobs: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(time.Minute),
				func() (river.JobArgs, *river.InsertOpts) {
					return deleteExpiredTransactionsArgs{}, &river.InsertOpts{Queue: assessmentTransactionsMaintenanceQueue}
				},
				&river.PeriodicJobOpts{RunOnStart: true},
			),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("creating river client: %w", err)
	}

	return &Client{
		RiverClient: riverClient,
		Pool:        pool,
		Queue:       queue,
		Worker:      worker,
	}, nil
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func podQueueName() string {
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		return sanitizeQueueName(hostname)
	}
	return river.QueueDefault
}

func sanitizeQueueName(hostname string) string {
	s := strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(hostname), "-"), "-")
	if s == "" {
		return river.QueueDefault
	}
	return "rvtools-" + s
}

func (c *Client) Stop(ctx context.Context) error {
	if err := c.RiverClient.Stop(ctx); err != nil {
		return err
	}
	c.Pool.Close()
	return nil
}

func CreatePgxPool(ctx context.Context, cfg *config.Config) (*pgxpool.Pool, error) {
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%s/%s",
		cfg.Database.User,
		cfg.Database.Password,
		cfg.Database.Hostname,
		cfg.Database.Port,
		cfg.Database.Name,
	)

	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parsing pool config: %w", err)
	}

	poolConfig.MaxConns = 10

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("creating pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging database: %w", err)
	}

	return pool, nil
}

func (deleteExpiredTransactionsArgs) Kind() string {
	return "delete_expired_assessment_transactions"
}

type deleteExpiredTransactionsWorker struct {
	river.WorkerDefaults[deleteExpiredTransactionsArgs]
	transactions store.AssessmentTransaction
}

func (w *deleteExpiredTransactionsWorker) Work(ctx context.Context, _ *river.Job[deleteExpiredTransactionsArgs]) error {
	return w.transactions.DeleteExpired(ctx)
}
