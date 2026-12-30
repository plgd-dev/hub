package serverMux

import (
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	pkgHttp "github.com/plgd-dev/hub/v2/pkg/net/http"
)

// New creates default server mux
//
// The path length fallback (POST with application/x-www-form-urlencoded
// dispatched to a GET handler, or to the method from X-HTTP-Method-Override)
// is disabled, because the HTTP method of the request must not change after
// the request has been authorized.
func New(opts ...runtime.ServeMuxOption) *runtime.ServeMux {
	intOpts := make([]runtime.ServeMuxOption, 0, 5+len(opts))
	intOpts = append(intOpts, runtime.WithDisablePathLengthFallback())
	intOpts = append(intOpts, runtime.WithDisableHTTPMethodOverride())
	intOpts = append(intOpts, runtime.WithErrorHandler(ErrorHandler))
	intOpts = append(intOpts, runtime.WithMarshalerOption(pkgHttp.ApplicationProtoJsonContentType, NewJsonpbMarshaler()))
	intOpts = append(intOpts, runtime.WithMarshalerOption(runtime.MIMEWildcard, NewJsonMarshaler()))
	intOpts = append(intOpts, opts...)
	return runtime.NewServeMux(intOpts...)
}
