package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/test/e2e/config"

	"github.com/kubev2v/migration-planner/api/v1alpha1"
	. "github.com/kubev2v/migration-planner/test/e2e/service"
	. "github.com/kubev2v/migration-planner/test/e2e/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

const makeTransactionExpiredStm = `
UPDATE assessment_transaction
SET expires_at = statement_timestamp() - interval '1 second'
WHERE id = '%s'::uuid
RETURNING id;
`

var _ = Describe("e2e-rvtools", func() {
	var (
		svc        PlannerService
		assessment *v1alpha1.AssessmentV2
		err        error
		startTime  time.Time
	)

	BeforeEach(func() {
		startTime = time.Now()

		svc, err = DefaultPlannerService()
		Expect(err).To(BeNil(), "Failed to create PlannerService")

		if assessment != nil && svc != nil { // Ensure cleanup on failure to avoid DB leftovers
			_ = svc.RemoveAssessment(*assessment.Id)
			assessment = nil
		}
	})

	AfterEach(func() {
		//zap.S().Info("Cleaning up after test...")
		testDuration := time.Since(startTime)
		zap.S().Infof("Test completed in: %s\n", testDuration.String())
		config.Cfg.Test.TestsExecutionTime[CurrentSpecReport().LeafNodeText] = testDuration
	})

	Context("rvtools", func() {
		It("Create an assessment from a rvtools file", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			// Generate a valid example Excel file that meets validation requirements
			exampleContent, err := CreateExample1Excel(uuid.New())
			Expect(err).To(BeNil(), "Failed to generate example Excel file")
			tmpFile, err := CreateTempExcelFile(exampleContent)
			Expect(err).To(BeNil(), "Failed to create temporary Excel file")
			defer func() { _ = os.Remove(tmpFile) }()

			// Create Assessment
			tx, err := svc.CreateRVToolsTransaction("assessment", tmpFile)
			Expect(err).To(BeNil(), "Failed to create transaction")
			Expect(tx.Files).To(HaveValue(ContainElement(HaveField("Filename", filepath.Base(tmpFile)))))
			_, err = waitForRVToolsJobs(svc, tx)
			Expect(err).To(BeNil())
			assessment, err = svc.CommitAssessmentTransaction(tx.AssessmentId, tx.TxId)
			Expect(err).To(BeNil(), "Failed to commit transaction")
			Expect(assessment).NotTo(BeNil())
			Expect(assessment.Name).To(HaveValue(Equal("assessment")))

			// Change The Assessment name
			updatedAssessment, err := svc.UpdateAssessment(*assessment.Id, "assessment1")
			Expect(err).To(BeNil())
			Expect(updatedAssessment.Name).To(HaveValue(Equal("assessment1")))

			// Delete the Assessment
			err = svc.RemoveAssessment(*assessment.Id)
			Expect(err).To(BeNil())

			// Verify deletion
			_, err = svc.GetAssessment(*assessment.Id)
			Expect(err).To(MatchError(ContainSubstring("status code: 404")))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})
	})

	Context("RVTools aggregation", func() {
		It("deletes one vCenter and reaggregates the remaining inventory", func() {
			firstVCenterID := uuid.New()
			secondVCenterID := uuid.New()

			firstContent, err := CreateValidTestExcel(firstVCenterID)
			Expect(err).NotTo(HaveOccurred())
			firstFile, err := CreateTempExcelFile(firstContent)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(firstFile) }()

			secondContent, err := CreateMultiClusterTestExcel(secondVCenterID)
			Expect(err).NotTo(HaveOccurred())
			secondFile, err := CreateTempExcelFile(secondContent)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(secondFile) }()

			const name = "v2-rvtools-delete-test"
			status, err := svc.CheckAssessmentName(name)
			Expect(err).NotTo(HaveOccurred())
			Expect(status).To(Equal(http.StatusOK))

			tx, err := svc.CreateRVToolsTransaction(name, firstFile)
			Expect(err).NotTo(HaveOccurred())
			assessmentID := tx.AssessmentId
			Expect(assessmentID).NotTo(Equal(uuid.Nil))
			Expect(tx.TxId).NotTo(Equal(uuid.Nil))
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(tx.AssessmentId, tx.TxId)
			})

			status, err = svc.CheckAssessmentName(name)
			Expect(err).NotTo(HaveOccurred())
			Expect(status).To(Equal(http.StatusConflict))

			Expect(svc.UploadAssessmentTransactionFile(assessmentID, tx.TxId, secondFile)).To(Succeed())
			draft, err := waitForRVToolsJobs(svc, tx)
			Expect(err).NotTo(HaveOccurred())
			Expect(draft.Files).To(HaveValue(ConsistOf(
				And(HaveField("Filename", filepath.Base(firstFile)), HaveField("Job.Status", v1alpha1.JobStatusCompleted)),
				And(HaveField("Filename", filepath.Base(secondFile)), HaveField("Job.Status", v1alpha1.JobStatusCompleted)),
			)))

			_, err = svc.GetAssessment(assessmentID)
			Expect(err).To(MatchError(ContainSubstring("status code: 404")))
			published, err := svc.CommitAssessmentTransaction(assessmentID, tx.TxId)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(svc.RemoveAssessment, assessmentID)
			Expect(published.Id).To(HaveValue(Equal(assessmentID)))
			_, err = svc.GetAssessmentTransaction(assessmentID, tx.TxId)
			Expect(err).To(MatchError(ContainSubstring("status code: 404")))

			before, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(before.Data.Data.Vms.Total).To(Equal(6))
			Expect(before.Vcenters).To(ConsistOf(
				v1alpha1.SubResource{Id: firstVCenterID.String()},
				v1alpha1.SubResource{Id: secondVCenterID.String()},
			))

			otherSvc, err := NewPlannerService(UserAuth("rvtools-intruder", "otherorg", config.Cfg.Test.DefaultEmailDomain))
			Expect(err).NotTo(HaveOccurred())
			status, err = otherSvc.DeleteVCenterInventory(assessmentID, firstVCenterID.String())
			Expect(status).To(Equal(http.StatusForbidden))
			Expect(err).To(HaveOccurred())

			status, err = svc.DeleteVCenterInventory(assessmentID, firstVCenterID.String())
			Expect(err).NotTo(HaveOccurred())
			Expect(status).To(Equal(http.StatusNoContent))

			after, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(after.Vcenters).To(ConsistOf(v1alpha1.SubResource{Id: secondVCenterID.String()}))
			Expect(after.Data.Data.Vms.Total).To(Equal(4))

			_, err = svc.GetVCenter(assessmentID, firstVCenterID.String())
			Expect(err).To(HaveOccurred())
			remainingVCenter, err := svc.GetVCenter(assessmentID, secondVCenterID.String())
			Expect(err).NotTo(HaveOccurred())
			Expect(remainingVCenter.Data.Id).To(Equal(secondVCenterID.String()))
			Expect(remainingVCenter.Data.Data.Vms.Total).To(Equal(4))

			status, err = svc.DeleteVCenterInventory(assessmentID, firstVCenterID.String())
			Expect(status).To(Equal(http.StatusNotFound))
			Expect(err).To(HaveOccurred())
			status, err = svc.DeleteVCenterInventory(uuid.New(), firstVCenterID.String())
			Expect(status).To(Equal(http.StatusNotFound))
			Expect(err).To(HaveOccurred())
		})

		It("aggregates a second vCenter inventory when the update transaction is committed", func() {
			firstVCenterID := uuid.New()
			secondVCenterID := uuid.New()

			firstContent, err := CreateValidTestExcel(firstVCenterID)
			Expect(err).NotTo(HaveOccurred())
			firstFile, err := CreateTempExcelFile(firstContent)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(firstFile) }()

			secondContent, err := CreateMultiClusterTestExcel(secondVCenterID)
			Expect(err).NotTo(HaveOccurred())
			secondFile, err := CreateTempExcelFile(secondContent)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(secondFile) }()

			created, err := createAssessmentFromRVTools(svc, "v2-rvtools-aggregation-test", firstFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(created.Id).NotTo(BeNil())
			assessmentID := *created.Id
			DeferCleanup(svc.RemoveAssessment, assessmentID)

			initial, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(initial.Data.Data.Vms.Total).To(Equal(2))
			Expect(initial.Data.Data.Vms.CpuCores.Total).To(Equal(6))
			Expect(initial.Data.Data.Vms.RamGB.Total).To(Equal(12))
			Expect(initial.Data.Data.Vms.PowerStates).To(Equal(map[string]int{
				"poweredOn":  1,
				"poweredOff": 1,
			}))
			Expect(initial.Vcenters).To(ConsistOf(v1alpha1.SubResource{Id: firstVCenterID.String()}))

			tx, err := svc.StartAssessmentTransaction(assessmentID, secondFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(tx.AssessmentId).To(Equal(assessmentID))
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(tx.AssessmentId, tx.TxId)
			})
			_, err = waitForRVToolsJobs(svc, tx)
			Expect(err).NotTo(HaveOccurred())

			beforeCommit, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(beforeCommit.Vcenters).To(Equal(initial.Vcenters))
			Expect(beforeCommit.Data.Data.Vms.Total).To(Equal(2))
			updated, err := svc.CommitAssessmentTransaction(assessmentID, tx.TxId)
			Expect(err).NotTo(HaveOccurred())
			Expect(updated.Id).To(HaveValue(Equal(assessmentID)))

			aggregated, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(aggregated.Data.Data.Vms.Total).To(Equal(6))
			Expect(aggregated.Data.Data.Vms.CpuCores.Total).To(Equal(24))
			Expect(aggregated.Data.Data.Vms.RamGB.Total).To(Equal(48))
			Expect(aggregated.Data.Data.Vms.PowerStates).To(Equal(map[string]int{
				"poweredOn":  4,
				"poweredOff": 2,
			}))
			Expect(aggregated.Vcenters).To(ConsistOf(
				v1alpha1.SubResource{Id: firstVCenterID.String()},
				v1alpha1.SubResource{Id: secondVCenterID.String()},
			))
		})

		It("upserts the same vCenter so re-uploading the identical file leaves the aggregate unchanged", func() {
			vCenterID := uuid.New()

			content, err := CreateValidTestExcel(vCenterID)
			Expect(err).NotTo(HaveOccurred())
			file, err := CreateTempExcelFile(content)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(file) }()

			created, err := createAssessmentFromRVTools(svc, "v2-rvtools-upsert-test", file)
			Expect(err).NotTo(HaveOccurred())
			Expect(created.Id).NotTo(BeNil())
			assessmentID := *created.Id
			DeferCleanup(svc.RemoveAssessment, assessmentID)

			initial, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(initial.Data.Data.Vms.Total).To(Equal(2))
			Expect(initial.Data.Data.Vms.CpuCores.Total).To(Equal(6))
			Expect(initial.Data.Data.Vms.RamGB.Total).To(Equal(12))
			Expect(initial.Data.Data.Vms.PowerStates).To(Equal(map[string]int{
				"poweredOn":  1,
				"poweredOff": 1,
			}))
			Expect(initial.Vcenters).To(ConsistOf(v1alpha1.SubResource{Id: vCenterID.String()}))

			tx, err := svc.StartAssessmentTransaction(assessmentID, file)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(tx.AssessmentId, tx.TxId)
			})
			_, err = waitForRVToolsJobs(svc, tx)
			Expect(err).NotTo(HaveOccurred())
			_, err = svc.CommitAssessmentTransaction(assessmentID, tx.TxId)
			Expect(err).NotTo(HaveOccurred())

			// Totals and vCenter list must be identical to the initial upload.
			afterUpsert, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(afterUpsert.Data.Data.Vms.Total).To(Equal(initial.Data.Data.Vms.Total))
			Expect(afterUpsert.Data.Data.Vms.CpuCores.Total).To(Equal(initial.Data.Data.Vms.CpuCores.Total))
			Expect(afterUpsert.Data.Data.Vms.RamGB.Total).To(Equal(initial.Data.Data.Vms.RamGB.Total))
			Expect(afterUpsert.Data.Data.Vms.PowerStates).To(Equal(initial.Data.Data.Vms.PowerStates))
			Expect(afterUpsert.Vcenters).To(ConsistOf(v1alpha1.SubResource{Id: vCenterID.String()}))
		})

		It("restricts an update transaction to its owner and discards staged inventory on rollback", func() {
			firstVCenterID := uuid.New()

			firstContent, err := CreateValidTestExcel(firstVCenterID)
			Expect(err).NotTo(HaveOccurred())
			firstFile, err := CreateTempExcelFile(firstContent)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(firstFile) }()

			secondContent, err := CreateMultiClusterTestExcel(uuid.New())
			Expect(err).NotTo(HaveOccurred())
			secondFile, err := CreateTempExcelFile(secondContent)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(secondFile) }()

			created, err := createAssessmentFromRVTools(svc, "v2-rvtools-authz-test", firstFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(created.Id).NotTo(BeNil())
			assessmentID := *created.Id
			DeferCleanup(svc.RemoveAssessment, assessmentID)

			// A user from a different organization must not be able to upload to it.
			otherSvc, err := NewPlannerService(UserAuth("rvtools-intruder", "otherorg", config.Cfg.Test.DefaultEmailDomain))
			Expect(err).NotTo(HaveOccurred())

			_, err = otherSvc.StartAssessmentTransaction(assessmentID, secondFile)
			Expect(err).To(MatchError(ContainSubstring("status code: 403")))

			tx, err := svc.StartAssessmentTransaction(assessmentID, secondFile)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(tx.AssessmentId, tx.TxId)
			})
			_, err = waitForRVToolsJobs(svc, tx)
			Expect(err).NotTo(HaveOccurred())
			Expect(otherSvc.RollbackAssessmentTransaction(assessmentID, tx.TxId)).
				To(MatchError(ContainSubstring("status code: 403")))
			Expect(svc.RollbackAssessmentTransaction(assessmentID, tx.TxId)).To(Succeed())
			_, err = svc.GetAssessmentTransaction(assessmentID, tx.TxId)
			Expect(err).To(MatchError(ContainSubstring("status code: 404")))

			// The assessment must remain untouched (single vCenter inventory).
			unchanged, err := svc.GetAssessment(assessmentID)
			Expect(err).NotTo(HaveOccurred())
			Expect(unchanged.Vcenters).To(ConsistOf(v1alpha1.SubResource{Id: firstVCenterID.String()}))
			Expect(unchanged.Data.Data.Vms.Total).To(Equal(2))
		})

		It("rejects uploading RVTools to a nonexistent assessment", func() {
			content, err := CreateMultiClusterTestExcel(uuid.New())
			Expect(err).NotTo(HaveOccurred())
			file, err := CreateTempExcelFile(content)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.Remove(file) }()

			tx, err := svc.StartAssessmentTransaction(uuid.New(), file)
			Expect(err).To(MatchError(ContainSubstring("status code: 404")))
			Expect(tx).To(BeNil())
		})
	})

	Context("corrupted files", func() {
		It("should reject invalid Excel file", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			// Create a corrupted Excel file
			tmpFile, err := CreateTempExcelFile([]byte("This is not an Excel file content"))
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			// Attempt to create assessment from corrupted file
			assessment, err = createAssessmentFromRVTools(svc, "corrupted-test", tmpFile)
			Expect(err).NotTo(BeNil())
			Expect(assessment).To(BeNil())
			Expect(err).To(MatchError(ContainSubstring("status code: 400")))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})

		It("should reject empty file", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			// Create an empty file
			tmpFile, err := CreateTempExcelFile([]byte{})
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			// Attempt to create assessment from empty file
			// Empty files are validated immediately at handler level before job creation
			assessment, err = createAssessmentFromRVTools(svc, "empty-test", tmpFile)
			Expect(err).NotTo(BeNil())
			Expect(assessment).To(BeNil())
			Expect(err).To(MatchError(ContainSubstring("status code: 400")))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})

		It("should handle missing sheets with metadata", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			// Create Excel file missing required sheets
			missingSheetsContent, err := CreateExcelOnlyWithVInfo(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(missingSheetsContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			// Attempt to create assessment from file with missing sheets
			assessment, err = createAssessmentFromRVTools(svc, "missing-sheets-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			DeferCleanup(svc.RemoveAssessment, *assessment.Id)
			inventory, err := svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			Expect(inventory.Data.Data.Vms.Total).To(Equal(1))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})

		Context("API edge cases", func() {
			It("should reject duplicate assessment names", func() {
				zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

				// Create a valid Excel file
				validContent, err := CreateValidTestExcel(uuid.New())
				Expect(err).To(BeNil())
				tmpFile, err := CreateTempExcelFile(validContent)
				Expect(err).To(BeNil())
				defer func() { _ = os.Remove(tmpFile) }()

				// Create first assessment
				assessment1, err := createAssessmentFromRVTools(svc, "duplicate-name-test", tmpFile)
				Expect(err).To(BeNil())
				defer func() {
					_ = svc.RemoveAssessment(*assessment1.Id)
				}()
				Expect(assessment1).NotTo(BeNil())

				status, err := svc.CheckAssessmentName("duplicate-name-test")
				Expect(err).NotTo(HaveOccurred())
				Expect(status).To(Equal(http.StatusConflict))

				assessment2, err := createAssessmentFromRVTools(svc, "duplicate-name-test", tmpFile)
				Expect(err).To(MatchError(ContainSubstring("status code: 409")))
				Expect(assessment2).To(BeNil())

				zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
			})

			It("should validate assessment name format", func() { // Todo: ECOPROJECT-3433
				zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

				// Create a valid Excel file
				validContent, err := CreateValidTestExcel(uuid.New())
				Expect(err).To(BeNil())
				tmpFile, err := CreateTempExcelFile(validContent)
				Expect(err).To(BeNil())
				defer func() { _ = os.Remove(tmpFile) }()

				// Test empty name - validated immediately at handler level
				assessment, err = createAssessmentFromRVTools(svc, "", tmpFile)
				Expect(err).NotTo(BeNil())
				Expect(assessment).To(BeNil())
				Expect(err.Error()).To(ContainSubstring("status code: 400"))

				// Test very long name - if validation added, would be immediate (400)
				// Currently no length validation, so job would be created and might succeed or fail
				longName := strings.Repeat("a", 1000)
				assessment, err = createAssessmentFromRVTools(svc, longName, tmpFile)
				Expect(err).NotTo(BeNil())
				Expect(assessment).To(BeNil())
				// Update this assertion based on actual validation implementation
				Expect(err.Error()).To(Or(ContainSubstring("status code: 400"), ContainSubstring("job failed")))

				// Test name with special characters - if validation added, would be immediate (400)
				// Currently no format validation, so job would be created and might succeed or fail
				assessment, err = createAssessmentFromRVTools(svc, "test@#$%^&*()", tmpFile)
				Expect(err).NotTo(BeNil())
				Expect(assessment).To(BeNil())
				// Update this assertion based on actual validation implementation
				Expect(err).To(Or(MatchError(ContainSubstring("status code: 400")), MatchError(ContainSubstring("job failed"))))

				zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
			})

			It("should handle large file uploads", func() {
				zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

				// Create a large Excel file
				largeContent, err := CreateLargeExcel(uuid.New())
				Expect(err).To(BeNil())
				tmpFile, err := CreateTempExcelFile(largeContent)
				Expect(err).To(BeNil())
				defer func() { _ = os.Remove(tmpFile) }()

				// Attempt to create assessment from large file
				assessment, err = createAssessmentFromRVTools(svc, "large-file-test", tmpFile)
				Expect(err).To(BeNil())
				Expect(assessment).NotTo(BeNil())

				// Clean up if successful
				err = svc.RemoveAssessment(*assessment.Id)
				Expect(err).To(BeNil())

				zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
			})

			It("should handle concurrent uploads", func() {
				zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

				// Create a valid Excel file
				validContent, err := CreateValidTestExcel(uuid.New())
				Expect(err).To(BeNil())
				tmpFile, err := CreateTempExcelFile(validContent)
				Expect(err).To(BeNil())
				defer func() { _ = os.Remove(tmpFile) }()

				// Create multiple assessments concurrently (simulate concurrent uploads)
				const count = 3
				type result struct {
					assessment *v1alpha1.AssessmentV2
					err        error
				}
				results := make(chan result, count)
				for i := 0; i < count; i++ {
					go func(index int) {
						created, err := createAssessmentFromRVTools(svc, fmt.Sprintf("concurrent-test-%d", index), tmpFile)
						results <- result{assessment: created, err: err}
					}(i)
				}

				var completed []result
				for i := 0; i < count; i++ {
					outcome := <-results
					completed = append(completed, outcome)
					if outcome.assessment != nil && outcome.assessment.Id != nil {
						DeferCleanup(svc.RemoveAssessment, *outcome.assessment.Id)
					}
				}
				for _, outcome := range completed {
					Expect(outcome.err).NotTo(HaveOccurred())
					Expect(outcome.assessment).NotTo(BeNil())
					Expect(outcome.assessment.Id).NotTo(BeNil())
				}

				zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
			})
		})
	})

	Context("inventory verification", func() {
		It("should build inventory with correct VM counts", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			excelContent, err := CreateValidTestExcel(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(excelContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			assessment, err = createAssessmentFromRVTools(svc, "inventory-vm-counts-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			defer func() { _ = svc.RemoveAssessment(*assessment.Id) }()

			// Verify the v2 inventory
			inventory, err := svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			Expect(inventory.Data.Data).NotTo(BeNil())
			Expect(inventory.Data.Data.Vms.Total).To(Equal(2))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})

		It("should have correct power state distribution", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			excelContent, err := CreateValidTestExcel(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(excelContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			assessment, err = createAssessmentFromRVTools(svc, "inventory-power-states-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			defer func() { _ = svc.RemoveAssessment(*assessment.Id) }()

			// Verify power states (1 poweredOn, 1 poweredOff from CreateValidTestExcel)
			inventory, err := svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			powerStates := inventory.Data.Data.Vms.PowerStates
			Expect(powerStates).NotTo(BeNil())
			Expect(powerStates["poweredOn"]).To(Equal(1))
			Expect(powerStates["poweredOff"]).To(Equal(1))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})

		It("should populate infrastructure data", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			excelContent, err := CreateValidTestExcel(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(excelContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			assessment, err = createAssessmentFromRVTools(svc, "inventory-infra-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			defer func() { _ = svc.RemoveAssessment(*assessment.Id) }()

			// Verify infrastructure data
			inventory, err := svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			infra := inventory.Data.Data.Infra
			Expect(infra.TotalHosts).To(Equal(2))
			Expect(infra.Hosts).NotTo(BeNil())
			Expect(*infra.Hosts).To(HaveLen(2))
			Expect(infra.Datastores).NotTo(BeEmpty())
			Expect(infra.VmsPerHostAverage).NotTo(BeNil())
			Expect(*infra.VmsPerHostAverage).To(Equal(1.0))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})

		It("should have resource breakdowns that sum correctly", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			excelContent, err := CreateValidTestExcel(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(excelContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			assessment, err = createAssessmentFromRVTools(svc, "inventory-resources-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			defer func() { _ = svc.RemoveAssessment(*assessment.Id) }()

			// Verify resource breakdowns (4 + 2 = 6 CPUs from CreateValidTestExcel)
			inventory, err := svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			vms := inventory.Data.Data.Vms
			Expect(vms.CpuCores.Total).To(Equal(6))
			// RAM: 8192 + 4096 = 12288 MB = 12 GB
			Expect(vms.RamGB.Total).To(Equal(12))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})
	})

	Context("multi-cluster inventory", func() {
		It("should handle multiple clusters correctly", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			excelContent, err := CreateMultiClusterTestExcel(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(excelContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			assessment, err = createAssessmentFromRVTools(svc, "multi-cluster-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			defer func() { _ = svc.RemoveAssessment(*assessment.Id) }()

			// Verify vCenter total matches sum of cluster VMs
			inventory, err := svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			Expect(inventory.Data.Data.Vms.Total).To(Equal(4))

			// Verify clusters are populated
			Expect(inventory.Vcenters).To(HaveLen(1))
			vcenterID := inventory.Vcenters[0].Id
			vcenter, err := svc.GetVCenter(*assessment.Id, vcenterID)
			Expect(err).To(BeNil())
			Expect(vcenter.Clusters).To(HaveLen(2))

			// Sum of cluster VMs should equal vCenter total
			var clusterVMTotal int
			for _, cluster := range vcenter.Clusters {
				c, err := svc.GetVCenterCluster(*assessment.Id, vcenterID, cluster.Id)
				Expect(err).To(BeNil())
				clusterVMTotal += c.Vms.Total
			}
			Expect(clusterVMTotal).To(Equal(4))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})

		It("should have consistent cluster totals", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			excelContent, err := CreateMultiClusterTestExcel(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(excelContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			assessment, err = createAssessmentFromRVTools(svc, "cluster-totals-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			defer func() { _ = svc.RemoveAssessment(*assessment.Id) }()

			// Each cluster should have 2 VMs
			_, err = svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			Expect(assessment.Vcenters).To(HaveLen(1))
			vcenterID := assessment.Vcenters[0].Id
			vcenter, err := svc.GetVCenter(*assessment.Id, vcenterID)
			Expect(err).To(BeNil())

			for _, cluster := range vcenter.Clusters {
				c, err := svc.GetVCenterCluster(*assessment.Id, vcenterID, cluster.Id)
				Expect(err).To(BeNil())
				Expect(c.Vms.Total).To(Equal(2), fmt.Sprintf("Cluster %s should have 2 VMs", cluster.Id))
			}

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})
	})

	Context("migration concerns", func() {
		It("should populate migration concerns in inventory", func() {
			zap.S().Infof("============Running test: %s============", CurrentSpecReport().LeafNodeText)

			excelContent, err := CreateExcelWithConcerns(uuid.New())
			Expect(err).To(BeNil())
			tmpFile, err := CreateTempExcelFile(excelContent)
			Expect(err).To(BeNil())
			defer func() { _ = os.Remove(tmpFile) }()

			assessment, err = createAssessmentFromRVTools(svc, "concerns-test", tmpFile)
			Expect(err).To(BeNil())
			Expect(assessment).NotTo(BeNil())
			defer func() { _ = svc.RemoveAssessment(*assessment.Id) }()

			// Verify total VMs (template VM is excluded at ingestion)
			inventory, err := svc.GetAssessment(*assessment.Id)
			Expect(err).To(BeNil())
			Expect(inventory.Data.Data.Vms.Total).To(Equal(2))

			// Verify that migratable count and total are not equal when concerns exist
			// vm-normal has RDM disk (Critical), vm-cbt-disabled has CBT warning
			vms := inventory.Data.Data.Vms
			Expect(vms.TotalMigratable).To(BeNumerically("<", vms.Total))

			zap.S().Infof("============Successfully Passed: %s=====", CurrentSpecReport().LeafNodeText)
		})
	})

	Context("transaction lifecycle", func() {
		It("reuses the open create draft for uploads with the same assessment name", func() {
			name := "rvtools-create-reuse-" + uuid.NewString()
			firstVCenter := uuid.New()
			firstContent, err := CreateValidTestExcel(firstVCenter)
			Expect(err).NotTo(HaveOccurred())
			firstFile, err := CreateTempExcelFile(firstContent)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.Remove, firstFile)

			secondVCenter := uuid.New()
			secondContent, err := CreateValidTestExcel(secondVCenter)
			Expect(err).NotTo(HaveOccurred())
			secondFile, err := CreateTempExcelFile(secondContent)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.Remove, secondFile)

			firstDraft, err := svc.CreateRVToolsTransaction(name, firstFile)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(firstDraft.AssessmentId, firstDraft.TxId)
			})
			Expect(firstDraft.AssessmentId).NotTo(Equal(uuid.Nil))
			Expect(firstDraft.TxId).NotTo(Equal(uuid.Nil))

			secondDraft, err := svc.CreateRVToolsTransaction(name, secondFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(secondDraft.TxId).To(Equal(firstDraft.TxId))
			Expect(secondDraft.AssessmentId).To(Equal(firstDraft.AssessmentId))

			draft, err := waitForRVToolsJobs(svc, firstDraft)
			Expect(err).NotTo(HaveOccurred())
			Expect(draft.Files).To(HaveValue(ConsistOf(
				And(HaveField("Filename", filepath.Base(firstFile)), HaveField("Job.Status", v1alpha1.JobStatusCompleted)),
				And(HaveField("Filename", filepath.Base(secondFile)), HaveField("Job.Status", v1alpha1.JobStatusCompleted)),
			)))

			published, err := svc.CommitAssessmentTransaction(firstDraft.AssessmentId, firstDraft.TxId)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(svc.RemoveAssessment, firstDraft.AssessmentId)
			Expect(published.Id).To(HaveValue(Equal(firstDraft.AssessmentId)))
			Expect(published.Vcenters).To(ConsistOf(
				v1alpha1.SubResource{Id: firstVCenter.String()},
				v1alpha1.SubResource{Id: secondVCenter.String()},
			))
			Expect(published.Data.Data.Vms.Total).To(Equal(4))
		})

		It("reuses the open update draft for uploads to the same assessment", func() {
			initialVCenter := uuid.New()
			initialContent, err := CreateValidTestExcel(initialVCenter)
			Expect(err).NotTo(HaveOccurred())
			initialFile, err := CreateTempExcelFile(initialContent)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.Remove, initialFile)

			initial, err := createAssessmentFromRVTools(svc, "rvtools-update-reuse-"+uuid.NewString(), initialFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(initial.Id).NotTo(BeNil())
			assessmentID := *initial.Id
			DeferCleanup(svc.RemoveAssessment, assessmentID)

			firstVCenter := uuid.New()
			firstContent, err := CreateValidTestExcel(firstVCenter)
			Expect(err).NotTo(HaveOccurred())
			firstFile, err := CreateTempExcelFile(firstContent)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.Remove, firstFile)

			secondVCenter := uuid.New()
			secondContent, err := CreateValidTestExcel(secondVCenter)
			Expect(err).NotTo(HaveOccurred())
			secondFile, err := CreateTempExcelFile(secondContent)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.Remove, secondFile)

			firstDraft, err := svc.StartAssessmentTransaction(assessmentID, firstFile)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(firstDraft.AssessmentId, firstDraft.TxId)
			})

			Expect(firstDraft.AssessmentId).To(Equal(assessmentID))
			Expect(firstDraft.TxId).NotTo(Equal(uuid.Nil))

			secondDraft, err := svc.StartAssessmentTransaction(assessmentID, secondFile)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(secondDraft.AssessmentId, secondDraft.TxId)
			})
			Expect(secondDraft.TxId).To(Equal(firstDraft.TxId))
			Expect(secondDraft.AssessmentId).To(Equal(assessmentID))

			draft, err := waitForRVToolsJobs(svc, firstDraft)
			Expect(err).NotTo(HaveOccurred())
			Expect(draft.Files).To(HaveValue(ConsistOf(
				And(HaveField("Filename", filepath.Base(firstFile)), HaveField("Job.Status", v1alpha1.JobStatusCompleted)),
				And(HaveField("Filename", filepath.Base(secondFile)), HaveField("Job.Status", v1alpha1.JobStatusCompleted)),
			)))

			published, err := svc.CommitAssessmentTransaction(assessmentID, firstDraft.TxId)
			Expect(err).NotTo(HaveOccurred())
			Expect(published.Id).To(HaveValue(Equal(assessmentID)))
			Expect(published.Vcenters).To(ConsistOf(
				v1alpha1.SubResource{Id: initialVCenter.String()},
				v1alpha1.SubResource{Id: firstVCenter.String()},
				v1alpha1.SubResource{Id: secondVCenter.String()},
			))
			Expect(published.Data.Data.Vms.Total).To(Equal(6))
		})

		It("removes expired drafts through scheduled cleanup", func(ctx SpecContext) {
			expiredName := "rvtools-expiry-" + uuid.NewString()
			expiredContent, err := CreateValidTestExcel(uuid.New())
			Expect(err).NotTo(HaveOccurred())
			expiredFile, err := CreateTempExcelFile(expiredContent)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.Remove, expiredFile)

			expired, err := svc.CreateRVToolsTransaction(expiredName, expiredFile)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(expired.AssessmentId, expired.TxId)
			})
			_, err = waitForRVToolsJobs(svc, expired)
			Expect(err).NotTo(HaveOccurred())

			activeVCenter := uuid.New()
			activeContent, err := CreateValidTestExcel(activeVCenter)
			Expect(err).NotTo(HaveOccurred())
			activeFile, err := CreateTempExcelFile(activeContent)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.Remove, activeFile)

			active, err := svc.CreateRVToolsTransaction("rvtools-active-"+uuid.NewString(), activeFile)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				_ = svc.RollbackAssessmentTransaction(active.AssessmentId, active.TxId)
			})
			_, err = waitForRVToolsJobs(svc, active)
			Expect(err).NotTo(HaveOccurred())

			status, err := svc.CheckAssessmentName(expiredName)
			Expect(err).NotTo(HaveOccurred())
			Expect(status).To(Equal(http.StatusConflict))

			queryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			output, err := suiteInfra.ExecPostgresQuery(queryCtx, fmt.Sprintf(makeTransactionExpiredStm, expired.TxId))
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(output)).To(Equal(expired.TxId.String()))

			Eventually(func() error {
				_, err := svc.GetAssessmentTransaction(expired.AssessmentId, expired.TxId)
				return err
			}).WithContext(ctx).WithTimeout(2 * time.Minute).WithPolling(time.Second).
				Should(MatchError(ContainSubstring("status code: 404")))
			status, err = svc.CheckAssessmentName(expiredName)
			Expect(err).NotTo(HaveOccurred())
			Expect(status).To(Equal(http.StatusOK))

			published, err := svc.CommitAssessmentTransaction(active.AssessmentId, active.TxId)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(svc.RemoveAssessment, active.AssessmentId)
			Expect(published.Id).To(HaveValue(Equal(active.AssessmentId)))
			Expect(published.Vcenters).To(ConsistOf(v1alpha1.SubResource{Id: activeVCenter.String()}))
			Expect(published.Data.Data.Vms.Total).To(Equal(2))
		})
	})
})

func createAssessmentFromRVTools(svc PlannerService, name, filename string) (*v1alpha1.AssessmentV2, error) {
	tx, err := svc.CreateRVToolsTransaction(name, filename)
	if err != nil {
		return nil, err
	}
	if _, err := waitForRVToolsJobs(svc, tx); err != nil {
		return nil, err
	}
	return svc.CommitAssessmentTransaction(tx.AssessmentId, tx.TxId)
}

func waitForRVToolsJobs(svc PlannerService, tx *v1alpha1.AssessmentTransaction) (*v1alpha1.AssessmentTransaction, error) {
	deadline := time.Now().Add(time.Minute)
	for {
		current, err := svc.GetAssessmentTransaction(tx.AssessmentId, tx.TxId)
		if err != nil {
			return nil, fmt.Errorf("waiting for RVTools transaction %s: %w", tx.TxId, err)
		}
		if current.Files == nil || len(*current.Files) == 0 {
			return nil, fmt.Errorf("RVTools transaction %s returned no file jobs", tx.TxId)
		}

		completed := true
		for _, file := range *current.Files {
			switch file.Job.Status {
			case v1alpha1.JobStatusCompleted:
			case v1alpha1.JobStatusPending, v1alpha1.JobStatusParsing, v1alpha1.JobStatusValidating:
				completed = false
			case v1alpha1.JobStatusFailed:
				if file.Job.Error != nil && *file.Job.Error != "" {
					return nil, fmt.Errorf("RVTools job %d for %q failed: %s", file.Job.Id, file.Filename, *file.Job.Error)
				}
				return nil, fmt.Errorf("RVTools job %d for %q failed", file.Job.Id, file.Filename)
			case v1alpha1.JobStatusCancelled:
				return nil, fmt.Errorf("RVTools job %d for %q was cancelled", file.Job.Id, file.Filename)
			default:
				return nil, fmt.Errorf("unexpected RVTools job %d status: %s", file.Job.Id, file.Job.Status)
			}
		}
		if completed {
			return current, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for RVTools transaction %s", tx.TxId)
		}
		time.Sleep(time.Second)
	}
}
