package v1alpha1_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/google/uuid"
	server "github.com/kubev2v/migration-planner/internal/api/server/image"
	"github.com/kubev2v/migration-planner/internal/config"
	handlers "github.com/kubev2v/migration-planner/internal/handlers/v1alpha1"
	"github.com/kubev2v/migration-planner/internal/image"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/pkg/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("agent image by token", Ordered, func() {
	var (
		s      store.Store
		gormdb *gorm.DB
	)

	BeforeAll(func() {
		cfg, err := config.New()
		Expect(err).To(BeNil())
		db, err := store.InitDB(cfg)
		Expect(err).To(BeNil())
		s = store.NewStore(db)
		gormdb = db
	})

	AfterAll(func() {
		_ = s.Close()
	})

	AfterEach(func() {
		gormdb.Exec("DELETE FROM image_infras;")
		gormdb.Exec("DELETE FROM sources;")
	})

	It("serves the appliance image tar for a valid presigned URL", func() {
		dir := GinkgoT().TempDir()
		body := []byte("fake-oci-archive")
		Expect(os.WriteFile(filepath.Join(dir, "migration-planner-agent.tar"), body, 0o644)).To(Succeed())
		cfg, err := config.New()
		Expect(err).To(BeNil())
		oldIsoPath := cfg.Service.IsoPath
		DeferCleanup(func() { cfg.Service.IsoPath = oldIsoPath })
		cfg.Service.IsoPath = filepath.Join(dir, "agent.iso")

		sourceID := uuid.New()
		tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID, "admin", "admin"))
		Expect(tx.Error).To(BeNil())
		tx = gormdb.Exec(fmt.Sprintf("INSERT INTO image_infras (source_id) VALUES ('%s');", sourceID))
		Expect(tx.Error).To(BeNil())

		sourceSrv := service.NewSourceService(s, nil)
		downloadURL, _, err := sourceSrv.GetSourceDownloadURL(context.Background(), sourceID, image.AppliancePathName)
		Expect(err).To(BeNil())

		parsed, err := url.Parse(downloadURL)
		Expect(err).To(BeNil())
		token := strings.Split(parsed.Path, "/")[5]
		Expect(token).NotTo(BeEmpty())
		Expect(strings.HasSuffix(parsed.Path, "/appliance")).To(BeTrue())

		h := handlers.NewImageHandler(s, cfg)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, parsed.Path, nil)
		ctx := context.WithValue(context.Background(), image.ResponseWriterKey, w)
		ctx = context.WithValue(ctx, image.RequestKey, r)
		resp, err := h.GetImageByToken(ctx, server.GetImageByTokenRequestObject{Token: token, Name: image.AppliancePathName})
		Expect(err).To(BeNil())
		Expect(resp).To(BeNil())
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(w.Body.Bytes()).To(Equal(body))

		// Without a valid served version (unset until OMA-1941 lands) the
		// stamping guard must leave the stored version untouched.
		var storedVersion *string
		tx = gormdb.Raw("SELECT agent_version FROM image_infras WHERE source_id = ?", sourceID).Scan(&storedVersion)
		Expect(tx.Error).To(BeNil())
		Expect(storedVersion).To(BeNil())
	})

	It("rejects an invalid token and reports a missing tar", func() {
		cfg, err := config.New()
		Expect(err).To(BeNil())
		oldIsoPath := cfg.Service.IsoPath
		DeferCleanup(func() { cfg.Service.IsoPath = oldIsoPath })
		cfg.Service.IsoPath = filepath.Join(GinkgoT().TempDir(), "agent.iso")
		h := handlers.NewImageHandler(s, cfg)

		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/image/bytoken/bad-token/appliance", nil)
		ctx := context.WithValue(context.Background(), image.ResponseWriterKey, w)
		ctx = context.WithValue(ctx, image.RequestKey, r)
		resp, err := h.GetImageByToken(ctx, server.GetImageByTokenRequestObject{Token: "bad-token", Name: image.AppliancePathName})
		Expect(err).To(BeNil())
		Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.GetImageByToken401JSONResponse{}).String()))

		sourceID := uuid.New()
		tx := gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID, "admin", "admin"))
		Expect(tx.Error).To(BeNil())
		tx = gormdb.Exec(fmt.Sprintf("INSERT INTO image_infras (source_id) VALUES ('%s');", sourceID))
		Expect(tx.Error).To(BeNil())

		sourceSrv := service.NewSourceService(s, nil)
		downloadURL, _, err := sourceSrv.GetSourceDownloadURL(context.Background(), sourceID, image.AppliancePathName)
		Expect(err).To(BeNil())
		parsed, err := url.Parse(downloadURL)
		Expect(err).To(BeNil())
		token := strings.Split(parsed.Path, "/")[5]

		resp, err = h.GetImageByToken(ctx, server.GetImageByTokenRequestObject{Token: token, Name: image.AppliancePathName})
		Expect(err).To(BeNil())
		Expect(reflect.TypeOf(resp).String()).To(Equal(reflect.TypeOf(server.GetImageByToken404JSONResponse{}).String()))
	})

	Context("download tracking", func() {
		var (
			sourceID uuid.UUID
			h        *handlers.ImageHandler
			token    string
			path     string
		)

		BeforeEach(func() {
			savedVersion := version.Get().AgentVersionName
			version.SetAgentVersionName("")
			DeferCleanup(func() { version.SetAgentVersionName(savedVersion) })

			cfg, err := config.New()
			Expect(err).NotTo(HaveOccurred())
			oldIsoPath := cfg.Service.IsoPath
			DeferCleanup(func() { cfg.Service.IsoPath = oldIsoPath })
			dir := GinkgoT().TempDir()
			cfg.Service.IsoPath = filepath.Join(dir, "agent.iso")
			Expect(os.WriteFile(filepath.Join(dir, image.AgentImageTarName), []byte("fake-oci-archive"), 0o644)).To(Succeed())

			sourceID = uuid.New()
			Expect(gormdb.Exec(fmt.Sprintf(insertSourceWithUsernameStm, sourceID, "admin", "admin")).Error).NotTo(HaveOccurred())
			Expect(gormdb.Exec("INSERT INTO image_infras (source_id) VALUES (?)", sourceID).Error).NotTo(HaveOccurred())
			downloadURL, _, err := service.NewSourceService(s, nil).GetSourceDownloadURL(context.Background(), sourceID, image.AppliancePathName)
			Expect(err).NotTo(HaveOccurred())
			parsed, err := url.Parse(downloadURL)
			Expect(err).NotTo(HaveOccurred())
			path = parsed.Path
			token = strings.Split(path, "/")[5]
			h = handlers.NewImageHandler(s, cfg)
		})

		expectDownloaded := func(expected bool) {
			source, err := s.Source().Get(context.Background(), sourceID)
			Expect(err).NotTo(HaveOccurred())
			Expect(source.ImageInfra.OVADownloaded).To(Equal(expected))
			Expect(source.ImageInfra.AgentVersion).To(BeNil())
		}

		It("does not record URL generation or HEAD requests as downloads", func() {
			expectDownloaded(false)
			resp, err := h.HeadImageByToken(context.Background(), server.HeadImageByTokenRequestObject{Token: token, Name: image.AppliancePathName})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp).To(BeAssignableToTypeOf(server.HeadImageByToken200Response{}))
			expectDownloaded(false)
		})

		DescribeTable("does not count container image updates as OVA downloads", func(headers map[string]string, status int, downloaded bool) {
			if downloaded {
				Expect(s.ImageInfra().MarkOVADownloaded(context.Background(), sourceID.String())).To(Succeed())
			}
			version.SetAgentVersionName("v0.33.0")
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, path, nil)
			for key, value := range headers {
				r.Header.Set(key, value)
			}
			ctx := context.WithValue(context.Background(), image.ResponseWriterKey, w)
			ctx = context.WithValue(ctx, image.RequestKey, r)
			resp, err := h.GetImageByToken(ctx, server.GetImageByTokenRequestObject{Token: token, Name: image.AppliancePathName})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp).To(BeNil())
			Expect(w.Code).To(Equal(status))
			source, err := s.Source().Get(context.Background(), sourceID)
			Expect(err).NotTo(HaveOccurred())
			Expect(source.ImageInfra.OVADownloaded).To(Equal(downloaded))
			Expect(source.ImageInfra.AgentVersion).NotTo(BeNil())
			Expect(*source.ImageInfra.AgentVersion).To(Equal("v0.33.0"))
		},
			Entry("full content leaves pending unchanged", nil, http.StatusOK, false),
			Entry("partial content leaves pending unchanged", map[string]string{"Range": "bytes=0-3"}, http.StatusPartialContent, false),
			Entry("full content preserves a previous OVA download", nil, http.StatusOK, true),
			Entry("partial content preserves a previous OVA download", map[string]string{"Range": "bytes=0-3"}, http.StatusPartialContent, true),
			Entry("invalid range", map[string]string{"Range": "bytes=1000-"}, http.StatusRequestedRangeNotSatisfiable, false),
			Entry("cached content", map[string]string{"If-None-Match": "*"}, http.StatusNotModified, false),
			Entry("failed precondition", map[string]string{"If-Match": "\"other-image\""}, http.StatusPreconditionFailed, false),
		)

		It("does not record failed OVA generation as a download", func() {
			GinkgoT().Setenv("MIGRATION_PLANNER_ISO_PATH", filepath.Join(GinkgoT().TempDir(), "missing.iso"))
			Expect(s.ImageInfra().UpdateAgentToken(context.Background(), sourceID.String(), "test-token")).To(Succeed())
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, path, nil)
			ctx := context.WithValue(context.Background(), image.ResponseWriterKey, w)
			ctx = context.WithValue(ctx, image.RequestKey, r)
			resp, err := h.GetImageByToken(ctx, server.GetImageByTokenRequestObject{Token: token, Name: "test.ova"})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp).To(BeAssignableToTypeOf(server.GetImageByToken500JSONResponse{}))
			expectDownloaded(false)
		})
	})
})
