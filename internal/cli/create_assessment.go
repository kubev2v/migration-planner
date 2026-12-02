package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/api/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/api/client"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/util/wait"
)

type CreateAssessmentOptions struct {
	GlobalOptions

	excelFile string
}

func DefaultCreateAssessmentOptions() *CreateAssessmentOptions {
	return &CreateAssessmentOptions{
		GlobalOptions: DefaultGlobalOptions(),
	}
}

func NewCmdCreateAssessment() *cobra.Command {
	o := DefaultCreateAssessmentOptions()
	cmd := &cobra.Command{
		Use:   "assessment NAME",
		Short: "Create an assessment",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.Complete(cmd, args); err != nil {
				return err
			}
			if err := o.Validate(args); err != nil {
				return err
			}
			return o.Run(cmd.Context(), args)
		},
		SilenceUsage: true,
	}

	o.Bind(cmd.Flags())
	return cmd
}

func (o *CreateAssessmentOptions) Bind(fs *pflag.FlagSet) {
	o.GlobalOptions.Bind(fs)

	fs.StringVarP(&o.excelFile, "file", "f", o.excelFile, "Path to the Rvtools .xlsx file")
}

func (o *CreateAssessmentOptions) Run(ctx context.Context, args []string) error {
	if o.excelFile == "" {
		return fmt.Errorf("must specify an Excel file")
	}

	c, err := o.Client()
	if err != nil {
		return fmt.Errorf("creating client: %w", err)
	}

	file, err := os.Open(o.excelFile)
	if err != nil {
		return fmt.Errorf("opening file: %w", err)
	}
	defer func() { _ = file.Close() }()

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	if err := writer.WriteField("name", args[0]); err != nil {
		return fmt.Errorf("writing name field: %w", err)
	}

	part, err := writer.CreateFormFile("file", filepath.Base(o.excelFile))
	if err != nil {
		return fmt.Errorf("creating form file: %w", err)
	}

	if _, err := io.Copy(part, file); err != nil {
		return fmt.Errorf("copying file content: %w", err)
	}

	if err := writer.Close(); err != nil {
		return fmt.Errorf("closing multipart writer: %w", err)
	}

	response, err := c.CreateRVToolsAssessmentV2WithBodyWithResponse(ctx, writer.FormDataContentType(), body)
	if err != nil {
		return fmt.Errorf("failed to create assessment: %w", err)
	}

	if response.StatusCode() != http.StatusAccepted {
		if response.JSON400 != nil {
			return fmt.Errorf("failed to create assessment: %s", response.JSON400.Message)
		}
		if response.JSON409 != nil {
			return fmt.Errorf("failed to create assessment: %s", response.JSON409.Message)
		}
		if response.JSON500 != nil {
			return fmt.Errorf("failed to create assessment: %s", response.JSON500.Message)
		}
		return fmt.Errorf("failed to create assessment: %s", response.Status())
	}

	tx := response.JSON202
	if tx == nil || tx.AssessmentId == uuid.Nil || tx.TxId == uuid.Nil || tx.Files == nil {
		return fmt.Errorf("failed to create assessment: received 202 response but body is empty or malformed")
	}

	txFiles := *tx.Files
	jobID := txFiles[0].Job.Id // Expect the transaction to have only one job using this command

	fmt.Printf("Waiting for RVTools processing job %d to complete.\n", jobID)
	if err := waitForRVToolsJob(ctx, c, jobID); err != nil {
		return fmt.Errorf("waiting for RVTools processing job %d: %w", jobID, err)
	}

	commit, err := c.CommitAssessmentTransactionWithResponse(ctx, tx.AssessmentId, tx.TxId)
	if err != nil {
		return fmt.Errorf("publishing assessment: %w", err)
	}
	if commit.StatusCode() != http.StatusOK {
		for _, apiErr := range []*v1alpha1.Error{commit.JSON400, commit.JSON401, commit.JSON403, commit.JSON404, commit.JSON409, commit.JSON500} {
			if apiErr != nil {
				return fmt.Errorf("publishing assessment: %s", apiErr.Message)
			}
		}
		return fmt.Errorf("publishing assessment: %s", commit.Status())
	}

	fmt.Printf("Assessment created (ID: %s).\n", tx.AssessmentId)
	return nil
}

func waitForRVToolsJob(ctx context.Context, c *client.ClientWithResponses, jobID int64) error {
	return wait.PollUntilContextTimeout(ctx, time.Second, 15*time.Minute, true, func(ctx context.Context) (bool, error) {
		response, err := c.GetJobWithResponse(ctx, jobID)
		if err != nil {
			return false, err
		}
		if response.StatusCode() != http.StatusOK {
			return false, fmt.Errorf("getting job status: %s", response.Status())
		}
		job := response.JSON200
		if job == nil {
			return false, fmt.Errorf("job response is empty or malformed")
		}

		switch job.Status {
		case v1alpha1.JobStatusCompleted:
			return true, nil
		case v1alpha1.JobStatusFailed:
			if job.Error != nil && *job.Error != "" {
				return false, fmt.Errorf("job failed: %s", *job.Error)
			}
			return false, fmt.Errorf("job failed")
		case v1alpha1.JobStatusCancelled:
			return false, fmt.Errorf("job was cancelled")
		case v1alpha1.JobStatusPending, v1alpha1.JobStatusValidating, v1alpha1.JobStatusParsing:
			return false, nil
		default:
			return false, fmt.Errorf("unexpected job status %q", job.Status)
		}
	})
}
