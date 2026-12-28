package v1alpha1

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/kubev2v/migration-event-streamer/pkg/events"
	imageServer "github.com/kubev2v/migration-planner/internal/api/server/image"
	"github.com/kubev2v/migration-planner/internal/auth"
	"github.com/kubev2v/migration-planner/internal/config"
	"github.com/kubev2v/migration-planner/internal/image"
	"github.com/kubev2v/migration-planner/internal/service/eventwrap"
	"github.com/kubev2v/migration-planner/internal/store"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/pkg/version"
	"go.uber.org/zap"
)

type ImageHandler struct {
	store  store.Store
	cfg    *config.Config
	outbox *eventwrap.OutboxService
}

// Make sure we conform to servers Service interface
var _ imageServer.Service = (*ImageHandler)(nil)

func NewImageHandler(store store.Store, cfg *config.Config) *ImageHandler {
	return &ImageHandler{
		store:  store,
		cfg:    cfg,
		outbox: eventwrap.NewOutboxService(store),
	}
}

func (h *ImageHandler) Health(ctx context.Context, request imageServer.HealthRequestObject) (imageServer.HealthResponseObject, error) {
	return nil, nil
}

func (h *ImageHandler) HeadImageByToken(ctx context.Context, req imageServer.HeadImageByTokenRequestObject) (imageServer.HeadImageByTokenResponseObject, error) {
	if err := image.ValidateToken(ctx, req.Token, h.getSourceKey); err != nil {
		return imageServer.HeadImageByToken401JSONResponse{Message: err.Error()}, nil
	}

	sourceId, err := image.IdFromJWT(req.Token)
	if err != nil {
		return nil, fmt.Errorf("failed to create the HTTP stream: %v", err)
	}
	_, err = h.getSource(ctx, sourceId)
	if err != nil {
		return imageServer.HeadImageByToken401JSONResponse{Message: "failed to create the HTTP stream"}, nil
	}

	return imageServer.HeadImageByToken200Response{}, nil
}

// serveAgentImage streams the appliance image tar and records the served
// version — the only signal a disconnected source ever received a newer
// image, since a disconnected appliance never reports back.
func (h *ImageHandler) serveAgentImage(ctx context.Context, writer http.ResponseWriter, httpReq *http.Request, source *model.Source) (imageServer.GetImageByTokenResponseObject, error) {
	if err := image.ServeAgentImageTar(writer, httpReq, h.cfg.Service.IsoPath); err != nil {
		if os.IsNotExist(err) {
			return imageServer.GetImageByToken404JSONResponse{Message: "agent image not available yet"}, nil
		}
		zap.S().Named("image_service").Errorw("failed to serve agent image", "source_id", source.ID, "error", err)
		return imageServer.GetImageByToken500JSONResponse{Message: "failed to serve agent image"}, nil
	}

	h.stampAgentVersion(ctx, source)

	// ServeAgentImageTar already wrote the response.
	return nil, nil
}

func (h *ImageHandler) recordOVADownload(source *model.Source, response middleware.WrapResponseWriter) {
	if response.Status() != http.StatusOK && response.Status() != http.StatusPartialContent {
		return
	}
	persistCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.store.ImageInfra().MarkOVADownloaded(persistCtx, source.ID.String()); err != nil {
		zap.S().Named("image_service").Warnw("failed to record OVA download", "error", err, "source_id", source.ID)
	}
}

// stampAgentVersion records the version of the agent embedded in the served
// ISO on the source; the value comes from the ISO's agent-version file.
func (h *ImageHandler) stampAgentVersion(ctx context.Context, source *model.Source) {
	versionInfo := version.Get()
	if !version.IsValidAgentVersion(versionInfo.AgentVersionName) {
		zap.S().Named("image_service").Warnw("agent version not valid, skipping storage", "source_id", source.ID, "agent_version_name", versionInfo.AgentVersionName, "agent_git_commit", versionInfo.AgentGitCommit)
		return
	}
	persistCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := h.store.ImageInfra().UpdateAgentVersion(persistCtx, source.ID.String(), versionInfo.AgentVersionName); err != nil {
		zap.S().Named("image_service").Warnw("failed to update agent version", "error", err, "source_id", source.ID, "agent_version", versionInfo.AgentVersionName)
	} else {
		zap.S().Named("image_service").Infow("stored agent version", "source_id", source.ID, "agent_version", versionInfo.AgentVersionName)
	}
}

func (h *ImageHandler) GetImageByToken(ctx context.Context, req imageServer.GetImageByTokenRequestObject) (imageServer.GetImageByTokenResponseObject, error) {
	writer, ok := ctx.Value(image.ResponseWriterKey).(http.ResponseWriter)
	if !ok {
		return imageServer.GetImageByToken500JSONResponse{Message: "error creating the HTTP stream"}, nil
	}
	httpReq, ok := ctx.Value(image.RequestKey).(*http.Request)
	if !ok {
		return imageServer.GetImageByToken500JSONResponse{Message: "error creating the HTTP stream"}, nil
	}

	if err := image.ValidateToken(ctx, req.Token, h.getSourceKey); err != nil {
		return imageServer.GetImageByToken401JSONResponse{Message: err.Error()}, nil
	}

	sourceId, err := image.IdFromJWT(req.Token)
	if err != nil {
		return nil, fmt.Errorf("failed to create the HTTP stream: %v", err)
	}
	source, err := h.getSource(ctx, sourceId)
	if err != nil {
		return imageServer.GetImageByToken401JSONResponse{Message: "failed to create the HTTP stream"}, nil
	}

	// The presigned appliance URL uses "appliance" as its {name} segment; OVA
	// names always end in ".ova", so the values cannot collide.
	if req.Name == image.AppliancePathName {
		return h.serveAgentImage(ctx, writer, httpReq, source)
	}

	imageBuilder := image.NewImageBuilder(source.ID)
	imageBuilder.WithImageInfra(source.ImageInfra)

	// Use pre-generated agent token from DB (stored at download URL creation time).
	// This ensures all pods produce byte-identical OVAs for Akamai LFO range requests.
	if source.ImageInfra.AgentToken != nil && *source.ImageInfra.AgentToken != "" {
		imageBuilder.WithAgentToken(*source.ImageInfra.AgentToken)
	} else {
		// Fallback for pre-migration sources: generate on the fly
		if err := generateAndSetAgentToken(ctx, source, h.store, imageBuilder); err != nil {
			return imageServer.GetImageByToken500JSONResponse{}, nil
		}
	}

	// Use source.CreatedAt as deterministic ModTime for TAR headers
	modTime := source.CreatedAt

	reader, _, err := imageBuilder.OpenSeekableReader(modTime)
	if err != nil {
		zap.S().Named("image_service").Errorw("failed to create seekable reader", "error", err)
		return imageServer.GetImageByToken500JSONResponse{Message: fmt.Sprintf("failed to create seekable reader: %s", err)}, nil
	}
	defer func() { _ = reader.Close() }()

	// Set headers before ServeContent.
	// ETag derived from source ID + creation time — deterministic across pods.
	// Must be strong (no W/ prefix) for Akamai LFO.
	etag := fmt.Sprintf(`"%s-%d"`, source.ID, modTime.Unix())
	writer.Header().Set("ETag", etag)
	writer.Header().Set("Content-Type", "application/ovf")
	writer.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, req.Name))

	// http.ServeContent handles Range requests, Content-Length, Last-Modified, etc.
	response := middleware.NewWrapResponseWriter(writer, httpReq.ProtoMajor)
	http.ServeContent(response, httpReq, req.Name, modTime, reader)
	h.recordOVADownload(source, response)

	downloadURLID, err := image.DownloadURLID(req.Token)
	if err == nil {
		payload := events.NewOVADownloadPayload(source.Username, source.ID.String(), downloadURLID)
		ceBytes, err := events.BuildCloudEvent(events.DownloadOVAEventType, payload)
		if err != nil {
			zap.S().Warnw("failed to build download event", "source_id", source.ID, "download_url_id", downloadURLID, "error", err)
		} else if err := h.outbox.Insert(ctx, eventwrap.EventTypeKafka, ceBytes); err != nil {
			zap.S().Warnw("failed to write download event to outbox", "source_id", source.ID, "download_url_id", downloadURLID, "error", err)
		}
	}

	h.stampAgentVersion(ctx, source)

	// Return nil — http.ServeContent already wrote the response.
	// Returning a response object would cause a duplicate WriteHeader.
	return nil, nil
}

func generateAndSetAgentToken(ctx context.Context, source *model.Source, storeInstance store.Store, imageBuilder *image.ImageBuilder) error {
	// get the key associated with source orgID to generate agent token
	var token string
	key, err := storeInstance.PrivateKey().Get(ctx, source.OrgID)
	if err != nil {
		if !errors.Is(err, store.ErrRecordNotFound) {
			return err
		}
		newKey, t, err := auth.GenerateAgentJWTAndKey(source)
		if err != nil {
			return err
		}
		if _, err := storeInstance.PrivateKey().Create(ctx, *newKey); err != nil {
			return err
		}
		token = t
	} else {
		t, err := auth.GenerateAgentJWT(key, source)
		if err != nil {
			return err
		}
		token = t
	}

	imageBuilder.WithAgentToken(token)

	// Persist so subsequent requests produce byte-identical OVAs (required for Akamai LFO)
	if err := storeInstance.ImageInfra().UpdateAgentToken(ctx, source.ID.String(), token); err != nil {
		zap.S().Named("image_service").Warnw("failed to persist fallback agent token", "error", err, "source_id", source.ID)
	}

	return nil
}

func (h *ImageHandler) getSourceKey(token *jwt.Token) (interface{}, error) {
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, fmt.Errorf("malformed token claims")
	}

	sourceId, ok := claims["sub"].(string)
	if !ok {
		return nil, fmt.Errorf("token missing 'sub' claim")
	}

	source, err := h.getSource(context.TODO(), sourceId)
	if err != nil {
		return nil, fmt.Errorf("invalid source ID: %w", err)
	}

	return []byte(source.ImageInfra.ImageTokenKey), nil
}

func (h *ImageHandler) getSource(ctx context.Context, sourceId string) (*model.Source, error) {
	sourceUUID, err := uuid.Parse(sourceId)
	if err != nil {
		return nil, fmt.Errorf("invalid source ID")
	}
	source, err := h.store.Source().Get(ctx, sourceUUID)
	if err != nil {
		return nil, fmt.Errorf("invalid source ID")
	}

	return source, nil
}
