package v1alpha1

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	. "github.com/onsi/gomega"
)

type downloadTrackingStore struct {
	store.Store
	infra *downloadTrackingImageInfra
}

type downloadTrackingImageInfra struct {
	store.ImageInfra
	sourceIDs []string
}

func (s *downloadTrackingStore) ImageInfra() store.ImageInfra {
	return s.infra
}

func (s *downloadTrackingImageInfra) MarkOVADownloaded(_ context.Context, sourceID string) error {
	s.sourceIDs = append(s.sourceIDs, sourceID)
	return nil
}

func TestRecordOVADownload(t *testing.T) {
	for _, tc := range []struct {
		name       string
		headers    map[string]string
		status     int
		downloaded bool
	}{
		{"full content", nil, http.StatusOK, true},
		{"partial content", map[string]string{"Range": "bytes=0-3"}, http.StatusPartialContent, true},
		{"invalid range", map[string]string{"Range": "bytes=1000-"}, http.StatusRequestedRangeNotSatisfiable, false},
		{"cached content", map[string]string{"If-None-Match": "*"}, http.StatusNotModified, false},
		{"failed precondition", map[string]string{"If-Match": "\"other-image\""}, http.StatusPreconditionFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			infra := &downloadTrackingImageInfra{}
			s := &downloadTrackingStore{infra: infra}
			h := &ImageHandler{store: s}
			source := &model.Source{ID: uuid.New()}
			r := httptest.NewRequest(http.MethodGet, "/test.ova", nil)
			for key, value := range tc.headers {
				r.Header.Set(key, value)
			}
			response := middleware.NewWrapResponseWriter(httptest.NewRecorder(), r.ProtoMajor)
			response.Header().Set("ETag", "\"test-image\"")
			http.ServeContent(response, r, "test.ova", time.Time{}, strings.NewReader("test-ova-content"))
			g.Expect(response.Status()).To(Equal(tc.status))
			h.recordOVADownload(source, response)
			if tc.downloaded {
				g.Expect(infra.sourceIDs).To(Equal([]string{source.ID.String()}))
			} else {
				g.Expect(infra.sourceIDs).To(BeEmpty())
			}
		})
	}
}
