package jwt

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

type (
	ClaimsFunc = func(ctx context.Context, method, uri string) jwt.ClaimsValidator
	Validator  interface {
		ParseWithClaims(ctx context.Context, token string, claims jwt.Claims) error
	}
	Interceptor = func(ctx context.Context, method, uri string) (context.Context, error)
)

type AuthArgs struct {
	URI    *regexp.Regexp
	Scopes []*regexp.Regexp
}

// RequestMatcher allows request without token validation.
//
// URI is matched against the whole path of the request, without the query
// string and the fragment, as if it was anchored by ^ and $. Requests with a
// path that is not in canonical form (dot segments, duplicate slashes or
// percent-encoded characters that differ from the default encoding) never
// match.
type RequestMatcher struct {
	Method string
	URI    *regexp.Regexp
}

func validateJWTWithValidator(validator Validator, claims ClaimsFunc) Interceptor {
	return func(ctx context.Context, method, uri string) (context.Context, error) {
		token, err := tokenFromCtx(ctx)
		if err != nil {
			return nil, err
		}
		err = validator.ParseWithClaims(ctx, token, claims(ctx, method, uri))
		if err != nil {
			return nil, fmt.Errorf("invalid token: %w", err)
		}
		return ctx, nil
	}
}

// whiteListPath returns the path of the request URI used to match the white list.
// It returns false if the path is not in canonical form, so it cannot be safely
// compared with the white list.
func whiteListPath(uri string) (string, bool) {
	u, err := url.ParseRequestURI(uri)
	if err != nil || u.Opaque != "" || u.RawPath != "" {
		return "", false
	}
	p := u.Path
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	if p == "/" {
		return p, true
	}
	// a single trailing slash is removed by the router, other non-canonical
	// forms (duplicate slashes, dot segments, empty segments) are not accepted
	if strings.HasSuffix(p, "//") {
		return "", false
	}
	trimmed := strings.TrimSuffix(p, "/")
	if trimmed == "" || path.Clean(trimmed) != trimmed {
		return "", false
	}
	return trimmed, true
}

type whiteListMatcher struct {
	method string
	uri    *regexp.Regexp
}

func makeWhiteList(whiteList []RequestMatcher) []whiteListMatcher {
	matchers := make([]whiteListMatcher, 0, len(whiteList))
	for _, wa := range whiteList {
		if wa.URI == nil {
			continue
		}
		matchers = append(matchers, whiteListMatcher{
			method: wa.Method,
			// match the whole path
			uri: regexp.MustCompile(`^(?:` + wa.URI.String() + `)$`),
		})
	}
	return matchers
}

func isWhiteListed(whiteList []whiteListMatcher, method, uri string) bool {
	if len(whiteList) == 0 {
		return false
	}
	p, ok := whiteListPath(uri)
	if !ok {
		return false
	}
	for _, wa := range whiteList {
		if strings.EqualFold(method, wa.method) && wa.uri.MatchString(p) {
			return true
		}
	}
	return false
}

// NewInterceptor authorizes HTTP request with validator.
func NewInterceptorWithValidator(validator Validator, auths map[string][]AuthArgs, whiteList ...RequestMatcher) Interceptor {
	validateJWT := validateJWTWithValidator(validator, MakeClaimsFunc(auths))
	matchers := makeWhiteList(whiteList)
	return func(ctx context.Context, method, uri string) (context.Context, error) {
		if isWhiteListed(matchers, method, uri) {
			return ctx, nil
		}
		return validateJWT(ctx, method, uri)
	}
}
