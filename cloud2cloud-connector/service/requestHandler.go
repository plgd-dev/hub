package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	router "github.com/gorilla/mux"
	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/plgd-dev/go-coap/v3/pkg/runner/periodic"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/uri"
	"github.com/plgd-dev/hub/v2/pkg/log"
	pkgHttp "github.com/plgd-dev/hub/v2/pkg/net/http"
	pkgHttpJwt "github.com/plgd-dev/hub/v2/pkg/net/http/jwt"
	pkgJwt "github.com/plgd-dev/hub/v2/pkg/security/jwt"
	pkgOAuth2 "github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	"go.opentelemetry.io/otel/trace"
)

const (
	cloudIDKey   = "CloudId"
	accountIDKey = "AccountId"
)

type ProvisionCacheData struct {
	linkedAccount store.LinkedAccount
	linkedCloud   store.LinkedCloud
	// browserBinding is the value of the cookie required by the OAuth callback. It is empty for a linking which
	// was not started in a browser yet.
	browserBinding string
	// responseMode is the OAuth response mode of the cloud which calls the callback.
	responseMode string
}

// RequestHandler handles incoming requests
type RequestHandler struct {
	ownerClaim         string
	validator          pkgHttpJwt.Validator
	administrators     map[string]struct{}
	maxRequestBodySize int64
	maxEventAge        time.Duration
	provider           *pkgOAuth2.PlgdProvider
	store              *Store
	provisionCache     *cache.Cache[string, ProvisionCacheData]
	subManager         *SubscriptionManager
	triggerTask        OnTaskTrigger
	tracerProvider     trace.TracerProvider
}

func logAndWriteErrorResponse(err error, statusCode int, w http.ResponseWriter) {
	log.Errorf("%w", err)
	w.Header().Set(events.ContentTypeKey, "text/plain")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(statusCode)
	if _, err2 := w.Write([]byte(err.Error())); err2 != nil { //nolint:gosec // G705: plain text with nosniff, not rendered as HTML
		log.Errorf("failed to write error response body: %w", err2)
	}
}

func NewRequestHandler(
	config HTTPConfig,
	provider *pkgOAuth2.PlgdProvider,
	subManager *SubscriptionManager,
	store *Store,
	triggerTask OnTaskTrigger,
	validator pkgHttpJwt.Validator,
	tracerProvider trace.TracerProvider,
) *RequestHandler {
	cache := cache.NewCache[string, ProvisionCacheData]()
	add := periodic.New(subManager.devicesSubscription.ctx.Done(), time.Minute*5)
	add(func(now time.Time) bool {
		cache.CheckExpirations(now)
		return true
	})
	administrators := make(map[string]struct{}, len(config.Authorization.Administrators))
	for _, a := range config.Authorization.Administrators {
		administrators[a] = struct{}{}
	}
	return &RequestHandler{
		ownerClaim:         config.Authorization.OwnerClaim,
		validator:          validator,
		administrators:     administrators,
		maxRequestBodySize: config.GetMaxRequestBodySize(),
		maxEventAge:        config.GetMaxEventAge(),
		provider:           provider,
		subManager:         subManager,
		store:              store,
		provisionCache:     cache,
		triggerTask:        triggerTask,
		tracerProvider:     tracerProvider,
	}
}

// getOwner returns the owner from the verified token of the request.
func (rh *RequestHandler) getOwner(r *http.Request) (string, error) {
	token, err := pkgHttp.GetToken(r.Header.Get("Authorization"))
	if err != nil {
		return "", fmt.Errorf("cannot get owner from Authorization header: %w", err)
	}
	if rh.validator == nil {
		return "", errors.New("cannot get owner from Authorization header: validator is not set")
	}
	claims := pkgJwt.Claims{}
	if err = rh.validator.ParseWithClaims(r.Context(), token, &claims); err != nil {
		return "", fmt.Errorf("cannot get owner from Authorization header: %w", err)
	}
	owner, err := claims.GetOwner(rh.ownerClaim)
	if err != nil {
		return "", fmt.Errorf("cannot get owner from Authorization header: %w", err)
	}
	if owner == "" {
		return "", fmt.Errorf("cannot get owner from Authorization header: claim '%v' was not found", rh.ownerClaim)
	}
	return owner, nil
}

func (rh *RequestHandler) isAdministrator(owner string) bool {
	_, ok := rh.administrators[owner]
	return ok
}

// canManageLinkedCloud reports whether the owner may delete the linked cloud.
func (rh *RequestHandler) canManageLinkedCloud(owner string, linkedCloud store.LinkedCloud) bool {
	if rh.isAdministrator(owner) {
		return true
	}
	return linkedCloud.OwnerID != "" && linkedCloud.OwnerID == owner
}

// canAddLinkedCloud reports whether the owner may add a linked cloud. When no administrator is configured,
// every authenticated user may add a linked cloud.
func (rh *RequestHandler) canAddLinkedCloud(owner string) bool {
	return len(rh.administrators) == 0 || rh.isAdministrator(owner)
}

func healthCheck(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// NewHTTP returns HTTP handler
func NewHTTP(requestHandler *RequestHandler, authInterceptor pkgHttpJwt.Interceptor, logger log.Logger) (http.Handler, error) {
	r := router.NewRouter()
	r.StrictSlash(true)
	r.Use(pkgHttp.CreateLoggingMiddleware(pkgHttp.WithLogger(logger)))
	r.Use(pkgHttp.CreateAuthMiddleware(authInterceptor, func(_ context.Context, w http.ResponseWriter, r *http.Request, err error) {
		logAndWriteErrorResponse(fmt.Errorf("cannot process request on %v: %w", r.RequestURI, err), http.StatusUnauthorized, w)
	}))

	// health check
	r.HandleFunc("/", healthCheck).Methods(http.MethodGet)

	// retrieve all linked clouds
	r.HandleFunc(uri.LinkedClouds, requestHandler.RetrieveLinkedClouds).Methods(http.MethodGet)
	// add linked cloud
	r.HandleFunc(uri.LinkedClouds, requestHandler.AddLinkedCloud).Methods(http.MethodPost)
	// delete linked cloud
	r.HandleFunc(uri.LinkedCloud, requestHandler.DeleteLinkedCloud).Methods(http.MethodDelete)
	// add linked account
	r.HandleFunc(uri.LinkedAccounts, requestHandler.AddLinkedAccount).Methods(http.MethodGet)
	// delete linked cloud
	r.HandleFunc(uri.LinkedAccount, requestHandler.DeleteLinkedAccount).Methods(http.MethodDelete)
	// notify linked cloud
	r.HandleFunc(uri.Events, requestHandler.ProcessEvent).Methods(http.MethodPost)

	r.HandleFunc(uri.OAuthCallback, requestHandler.OAuthCallback).Methods(http.MethodGet, http.MethodPost)

	return r, nil
}
