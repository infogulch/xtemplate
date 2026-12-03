// Package dotauthz implements a lightweight, native ReBAC authorization
// provider for xtemplate. It implements [xtemplate.MetaHandler] (parsing
// {{meta "authz" ...}} template directives and verifying full route coverage at
// build / check time), [xtemplate.Middleware] (fail-closed HTTP enforcement
// before templates, SSE, static files, or custom handlers run), and
// [xtemplate.DotProvider] (exposing .Authz to templates so UI controls stay in
// sync with middleware enforcement).
//
// Configuration is strictly operational (identity headers, trusted proxies,
// user role assignments, and SQL connection). Authorization policy — route
// rules, public paths, and role hierarchy — lives alongside routes in
// templates via {{meta "authz" ...}} declarations and hidden template files
// (e.g. .authz.html).
package dotauthz

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/infogulch/xtemplate"
)

// DefaultUserHeader is the default HTTP header inspected for the authenticated
// user ID when the request arrives from a trusted proxy.
const DefaultUserHeader = "X-Remote-User"

const metaKey = "authz"

func init() {
	xtemplate.RegisterPlugin("authz", func() xtemplate.Plugin { return &DotAuthzConfig{} })
}

// WithAuthz creates an [xtemplate.Option] that adds an authz provider to the
// config. cfg is copied by value when WithAuthz is called; each Instance/Reload
// build receives a fresh copy with runtime state cleared. Injected DB handles
// are shared intentionally and are not closed by [DotAuthzConfig.Close].
func WithAuthz(cfg DotAuthzConfig) xtemplate.Option {
	return xtemplate.WithPlugin(func() xtemplate.Plugin {
		cp := cfg
		cp.TrustedProxies = slices.Clone(cfg.TrustedProxies)
		if cfg.UserRoles != nil {
			cp.UserRoles = make(map[string][]string, len(cfg.UserRoles))
			for k, v := range cfg.UserRoles {
				cp.UserRoles[k] = slices.Clone(v)
			}
		}
		cp.clearAllRuntime()
		return &cp
	})
}

// CheckRequest carries request and identity context to a Go [CheckFunc].
type CheckRequest struct {
	User       string
	Roles      []string
	Method     string
	Path       string
	Pattern    string
	PathValues map[string]string
}

// CheckFunc is an optional Go-API hook for dynamic object-level authorization.
type CheckFunc func(ctx context.Context, req CheckRequest) (bool, error)

// DotAuthzConfig configures the operational settings of the native ReBAC
// authorization provider. Route authorization rules, public paths, and role
// hierarchy are declared in templates via {{meta "authz" ...}}.
type DotAuthzConfig struct {
	// Name is the dot field name contributed by this provider (e.g. "Authz" -> {{.Authz}}).
	Name string `json:"name"`

	// UserHeader is the header carrying the authenticated user ID.
	// Defaults to "X-Remote-User". Trusted only when r.RemoteAddr matches TrustedProxies.
	UserHeader string `json:"user_header,omitempty"`

	// RolesHeader is an optional header carrying comma-separated roles for the
	// authenticated user. Trusted only when r.RemoteAddr matches TrustedProxies.
	RolesHeader string `json:"roles_header,omitempty"`

	// TrustedProxies lists proxy IP addresses or CIDR prefixes whose identity
	// headers are trusted (e.g. "127.0.0.1", "::1", "10.0.0.0/8").
	// Empty means no proxy is trusted (all requests treated as anonymous).
	//
	// Security: every proxy in TrustedProxies MUST unconditionally strip or
	// overwrite incoming client UserHeader and RolesHeader values on all routes
	// (including public routes), and xtemplate should not be exposed directly on
	// untrusted interfaces that spoofed local traffic could reach.
	TrustedProxies []string `json:"trusted_proxies,omitempty"`

	// UserRoles maps user IDs to static roles (e.g. {"alice": ["admin"]}).
	UserRoles map[string][]string `json:"user_roles,omitempty"`

	// Driver and ConnStr open a SQL database for rule query / role_query checks
	// (e.g. driver "sqlite3", connstr "file:./app.sqlite"). Ignored if DB is set.
	Driver  string `json:"driver,omitempty"`
	ConnStr string `json:"connstr,omitempty"`

	// DB injects an existing *sql.DB from Go (not closed on instance retire).
	DB *sql.DB `json:"-"`

	// Check is an optional Go-only hook invoked ONLY on rules that explicitly
	// declare the "check" directive in {{meta "authz" ...}} (evaluated after any
	// static allow roles or SQL query/role_query on that rule).
	Check CheckFunc `json:"-"`

	// State populated in HandleMeta (offline-safe, runs before Init).
	roleClosure map[string]map[string]bool
	mux         *http.ServeMux
	needsDB     bool

	// State populated in Init.
	userHeader      string
	trustedPrefixes []netip.Prefix
	closeOnce       func() error
}

var (
	_ xtemplate.DotProvider = (*DotAuthzConfig)(nil)
	_ xtemplate.Middleware  = (*DotAuthzConfig)(nil)
	_ xtemplate.MetaHandler = (*DotAuthzConfig)(nil)
	_ xtemplate.Initializer = (*DotAuthzConfig)(nil)
	_ xtemplate.Closer      = (*DotAuthzConfig)(nil)
)

func (c *DotAuthzConfig) clearAllRuntime() {
	c.roleClosure = nil
	c.mux = nil
	c.needsDB = false
	c.userHeader = ""
	c.trustedPrefixes = nil
	c.closeOnce = nil
}

// FieldName returns the dot field name contributed by this provider.
func (c *DotAuthzConfig) FieldName() string { return c.Name }

// Prototype returns the per-request dot field type.
func (c *DotAuthzConfig) Prototype() any { return &DotAuthz{} }

type identityCtxKey struct {
	cfg *DotAuthzConfig
}

type identity struct {
	user  string
	roles []string
}

type ruleSpec struct {
	pattern   string
	source    string
	public    bool
	anyAuth   bool
	deny      bool
	useCheck  bool
	allow     []string
	query     string
	roleQuery string
	params    []string
}

type compiledRule struct {
	pattern   string
	public    bool
	anyAuth   bool
	deny      bool
	useCheck  bool
	allowSet  map[string]bool
	query     string
	roleQuery string
	params    []string
	wildcards []string
}

// matchWriter acts as a dummy http.ResponseWriter when querying the internal
// ServeMux: matched rule handlers populate rule and pathValues directly on it
// (avoiding context.WithValue allocations), while ServeMux 404/405/redirect
// writes record status and leave rule == nil.
type matchWriter struct {
	rule       *compiledRule
	pathValues map[string]string
	status     int
}

func (*matchWriter) Header() http.Header         { return make(http.Header) }
func (*matchWriter) Write(p []byte) (int, error) { return len(p), nil }
func (m *matchWriter) WriteHeader(code int)      { m.status = code }

// HandleMeta parses all {{meta "authz" ...}} declarations from routes and hidden
// template files, validates operational settings offline, compiles rules onto
// an internal http.ServeMux, and verifies that every registered route is
// covered by an auth rule.
func (c *DotAuthzConfig) HandleMeta(routes []xtemplate.RouteInfo) ([]string, error) {
	c.roleClosure = nil
	c.mux = nil
	c.needsDB = false

	// Validate operational config that can be checked offline (e.g. xtemplate check).
	for _, entry := range c.TrustedProxies {
		if _, err := parseProxyPrefix(entry); err != nil {
			return []string{metaKey}, fmt.Errorf("dotauthz: invalid trusted_proxies entry %q: %w", entry, err)
		}
	}
	if c.DB == nil && ((c.Driver != "") != (c.ConnStr != "")) {
		return []string{metaKey}, fmt.Errorf("dotauthz: both driver and connstr are required when configuring SQL")
	}

	roles := make(map[string][]string)
	var specs []*ruleSpec

	for _, ri := range routes {
		var authMetas []xtemplate.Meta
		for _, m := range ri.Meta {
			if m.Name == metaKey {
				authMetas = append(authMetas, m)
			}
		}
		if len(authMetas) == 0 {
			continue
		}

		if ri.Pattern != "" {
			spec := &ruleSpec{pattern: ri.Pattern, source: ri.Path}
			for _, m := range authMetas {
				if len(m.Args) == 0 {
					return []string{metaKey}, fmt.Errorf("dotauthz: empty meta %q on route %q (%s)", metaKey, ri.Pattern, ri.Path)
				}
				for _, arg := range m.Args {
					if err := applyRouteClause(spec, arg); err != nil {
						return []string{metaKey}, fmt.Errorf("dotauthz: route %q (%s): %w", ri.Pattern, ri.Path, err)
					}
				}
			}
			specs = append(specs, spec)
		} else {
			for _, m := range authMetas {
				if len(m.Args) == 0 {
					return []string{metaKey}, fmt.Errorf("dotauthz: empty meta %q in %s", metaKey, ri.Path)
				}
				parsed, err := parseHiddenMeta(m.Args, ri.Path, roles)
				if err != nil {
					return []string{metaKey}, fmt.Errorf("dotauthz: %s: %w", ri.Path, err)
				}
				specs = append(specs, parsed...)
			}
		}
	}

	c.roleClosure = buildRoleClosure(roles)

	mux := http.NewServeMux()
	needsDB := false

	for _, spec := range specs {
		cr, ruleNeedsDB, err := c.compileRule(spec)
		if err != nil {
			return []string{metaKey}, err
		}
		if ruleNeedsDB {
			needsDB = true
		}
		if err := registerRule(mux, cr); err != nil {
			return []string{metaKey}, err
		}
	}

	if needsDB && c.DB == nil && c.Driver == "" {
		return []string{metaKey}, fmt.Errorf("dotauthz: rule uses query/role_query but no SQL database (driver/connstr or DB) is configured")
	}

	c.mux = mux
	c.needsDB = needsDB

	// Verify every registered route is 100% covered by compiled authz rules.
	cc := newCoverageChecker(mux, specs)
	var uncovered []string
	for _, ri := range routes {
		if ri.Pattern == "" {
			continue
		}
		if !cc.covers(ri.Pattern) {
			uncovered = append(uncovered, ri.Pattern)
		}
	}
	if len(uncovered) > 0 {
		return []string{metaKey}, fmt.Errorf("dotauthz: uncovered route(s) without auth rules: %s", strings.Join(uncovered, ", "))
	}

	return []string{metaKey}, nil
}

func applyRouteClause(spec *ruleSpec, raw string) error {
	verb, rest, _ := strings.Cut(strings.TrimSpace(raw), " ")
	rest = strings.TrimSpace(rest)
	switch verb {
	case "public":
		if rest != "" {
			return fmt.Errorf(`"public" on a route takes no arguments (got %q)`, rest)
		}
		spec.public = true
	case "authenticated":
		if rest != "" {
			return fmt.Errorf(`"authenticated" on a route takes no arguments (got %q)`, rest)
		}
		spec.anyAuth = true
	case "deny":
		if rest != "" {
			return fmt.Errorf(`"deny" on a route takes no arguments (got %q)`, rest)
		}
		spec.deny = true
	case "check":
		if rest != "" {
			return fmt.Errorf(`"check" on a route takes no arguments (got %q)`, rest)
		}
		spec.useCheck = true
	case "allow":
		return applyAllow(spec, rest)
	case "query":
		return applyQuery(spec, rest)
	case "role_query":
		return applyRoleQuery(spec, rest)
	case "params":
		return applyParams(spec, rest)
	case "role":
		return fmt.Errorf(`"role" must be declared in a hidden template file (e.g. .authz.html)`)
	case "pattern":
		return fmt.Errorf(`"pattern" is only allowed in a hidden template file (route pattern %q is implicit)`, spec.pattern)
	default:
		return fmt.Errorf("unknown auth directive %q", verb)
	}
	return nil
}

func parseHiddenMeta(args []string, source string, roles map[string][]string) ([]*ruleSpec, error) {
	var specs []*ruleSpec
	var cur *ruleSpec

	for _, raw := range args {
		verb, rest, _ := strings.Cut(strings.TrimSpace(raw), " ")
		rest = strings.TrimSpace(rest)
		switch verb {
		case "role":
			fields := strings.Fields(rest)
			if len(fields) < 2 {
				return nil, fmt.Errorf(`"role" requires a parent role and at least one implied role (got %q)`, raw)
			}
			roles[fields[0]] = append(roles[fields[0]], fields[1:]...)
			cur = nil
		case "pattern":
			if rest == "" {
				return nil, fmt.Errorf(`"pattern" requires a ServeMux route pattern`)
			}
			cur = &ruleSpec{pattern: rest, source: source}
			specs = append(specs, cur)
		case "public", "authenticated", "deny", "check":
			target := cur
			if rest != "" {
				target = &ruleSpec{pattern: rest, source: source}
				specs = append(specs, target)
				cur = nil
			} else if target == nil {
				return nil, fmt.Errorf(`%q requires a route pattern (e.g. "%s GET /assets/") or a preceding "pattern <mux-pattern>"`, verb, verb)
			}
			switch verb {
			case "public":
				target.public = true
			case "authenticated":
				target.anyAuth = true
			case "deny":
				target.deny = true
			case "check":
				target.useCheck = true
			}
		case "allow":
			if cur == nil {
				return nil, fmt.Errorf(`"allow" requires a preceding "pattern <mux-pattern>"`)
			}
			if err := applyAllow(cur, rest); err != nil {
				return nil, err
			}
		case "query":
			if cur == nil {
				return nil, fmt.Errorf(`"query" requires a preceding "pattern <mux-pattern>"`)
			}
			if err := applyQuery(cur, rest); err != nil {
				return nil, err
			}
		case "role_query":
			if cur == nil {
				return nil, fmt.Errorf(`"role_query" requires a preceding "pattern <mux-pattern>"`)
			}
			if err := applyRoleQuery(cur, rest); err != nil {
				return nil, err
			}
		case "params":
			if cur == nil {
				return nil, fmt.Errorf(`"params" requires a preceding "pattern <mux-pattern>"`)
			}
			if err := applyParams(cur, rest); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unknown auth directive %q", verb)
		}
	}
	return specs, nil
}

func applyAllow(spec *ruleSpec, rest string) error {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return fmt.Errorf(`"allow" requires at least one role name`)
	}
	for _, f := range fields {
		if f == "*" {
			return fmt.Errorf(`use "authenticated" instead of "allow *"`)
		}
		spec.allow = append(spec.allow, f)
	}
	return nil
}

func applyQuery(spec *ruleSpec, rest string) error {
	if rest == "" {
		return fmt.Errorf(`"query" requires a SQL query`)
	}
	if spec.query != "" {
		return fmt.Errorf(`duplicate "query" directive on rule %q`, spec.pattern)
	}
	spec.query = rest
	return nil
}

func applyRoleQuery(spec *ruleSpec, rest string) error {
	if rest == "" {
		return fmt.Errorf(`"role_query" requires a SQL query`)
	}
	if spec.roleQuery != "" {
		return fmt.Errorf(`duplicate "role_query" directive on rule %q`, spec.pattern)
	}
	spec.roleQuery = rest
	return nil
}

func applyParams(spec *ruleSpec, rest string) error {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return fmt.Errorf(`"params" requires at least one parameter name`)
	}
	if len(spec.params) > 0 {
		return fmt.Errorf(`duplicate "params" directive on rule %q`, spec.pattern)
	}
	spec.params = fields
	return nil
}

func (c *DotAuthzConfig) compileRule(spec *ruleSpec) (*compiledRule, bool, error) {
	hasPolicy := len(spec.allow) > 0 || spec.query != "" || spec.roleQuery != "" || spec.useCheck
	hasAllow := spec.anyAuth || hasPolicy
	if spec.deny && (spec.public || hasAllow) {
		return nil, false, fmt.Errorf("dotauthz: rule %q cannot combine \"deny\" with other directives", spec.pattern)
	}
	if spec.public && hasAllow {
		return nil, false, fmt.Errorf("dotauthz: rule %q cannot combine \"public\" with other directives", spec.pattern)
	}
	if spec.anyAuth && hasPolicy {
		return nil, false, fmt.Errorf("dotauthz: rule %q cannot combine \"authenticated\" with other directives", spec.pattern)
	}
	if !spec.deny && !spec.public && !hasAllow {
		return nil, false, fmt.Errorf("dotauthz: rule %q must specify public, authenticated, deny, allow, query, role_query, or check", spec.pattern)
	}
	if spec.useCheck && c.Check == nil {
		return nil, false, fmt.Errorf("dotauthz: rule %q uses \"check\" but DotAuthzConfig.Check is nil", spec.pattern)
	}
	if spec.roleQuery != "" && len(spec.allow) == 0 {
		return nil, false, fmt.Errorf("dotauthz: rule %q sets role_query without allow roles", spec.pattern)
	}

	wildcards := extractWildcards(spec.pattern)
	cr := &compiledRule{
		pattern:   spec.pattern,
		public:    spec.public,
		anyAuth:   spec.anyAuth,
		deny:      spec.deny,
		useCheck:  spec.useCheck,
		allowSet:  make(map[string]bool, len(spec.allow)),
		query:     spec.query,
		roleQuery: spec.roleQuery,
		wildcards: wildcards,
	}
	for _, role := range spec.allow {
		cr.allowSet[role] = true
	}

	needsDB := false
	if cr.query != "" || cr.roleQuery != "" {
		needsDB = true
		if len(spec.params) > 0 {
			for _, p := range spec.params {
				if p != "user" && p != "method" && p != "path" && !slices.Contains(wildcards, p) {
					return nil, false, fmt.Errorf("dotauthz: rule %q references unknown param %q (available: user, method, path, %v)", spec.pattern, p, wildcards)
				}
			}
			cr.params = slices.Clone(spec.params)
		} else {
			cr.params = append([]string{"user"}, wildcards...)
		}
	} else if len(spec.params) > 0 {
		return nil, false, fmt.Errorf("dotauthz: rule %q sets params without query or role_query", spec.pattern)
	}

	return cr, needsDB, nil
}

func registerRule(mux *http.ServeMux, cr *compiledRule) error {
	return catchPanic(fmt.Sprintf("invalid auth pattern %q", cr.pattern), func() {
		mux.HandleFunc(cr.pattern, func(w http.ResponseWriter, r *http.Request) {
			mw, ok := w.(*matchWriter)
			if !ok {
				return
			}
			mw.rule = cr
			if len(cr.wildcards) > 0 {
				mw.pathValues = make(map[string]string, len(cr.wildcards))
				for _, name := range cr.wildcards {
					mw.pathValues[name] = r.PathValue(name)
				}
			}
		})
	})
}

type coverageChecker struct {
	mux          *http.ServeMux
	freshSeg     string
	freshMethod  string
	maxRuleDepth int
}

func newCoverageChecker(mux *http.ServeMux, specs []*ruleSpec) coverageChecker {
	cc := coverageChecker{
		mux:         mux,
		freshSeg:    "__xt_check__",
		freshMethod: "XTCHECK",
	}
	for _, spec := range specs {
		for strings.Contains(spec.pattern, cc.freshSeg) {
			cc.freshSeg += "_"
		}
		for strings.Contains(spec.pattern, cc.freshMethod) {
			cc.freshMethod += "X"
		}
		if d := patternSegmentDepth(spec.pattern); d > cc.maxRuleDepth {
			cc.maxRuleDepth = d
		}
	}
	return cc
}

// covers reports whether every concrete request matched by pattern is also
// matched by at least one rule in cc.mux.
//
// Fresh method and segment tokens (guaranteed absent from every authz rule
// pattern) act as universal witnesses for methodless patterns and wildcards.
// Subtree and "{name...}" patterns are probed at every segment depth from 0
// through maxRuleDepth+1 (with and without trailing slash), which is exact
// because no finite set of fixed-depth rules can cover depth > maxRuleDepth.
func (cc coverageChecker) covers(pattern string) bool {
	if cc.mux == nil {
		return false
	}
	method, host, paths := cc.probesFor(pattern)
	for _, p := range paths {
		var mw matchWriter
		req := http.Request{
			Method: method,
			Host:   host,
			URL:    &url.URL{Path: p},
		}
		cc.mux.ServeHTTP(&mw, &req)
		if mw.rule == nil {
			return false
		}
	}
	return true
}

func (cc coverageChecker) probesFor(pattern string) (method, host string, paths []string) {
	rest := strings.TrimSpace(pattern)
	if idx := strings.IndexAny(rest, " \t"); idx >= 0 {
		method = rest[:idx]
		rest = strings.TrimSpace(rest[idx+1:])
	} else {
		method = cc.freshMethod
	}
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return method, rest, []string{"/"}
	}
	host = rest[:slash]
	rawPath := rest[slash:]

	if strings.HasSuffix(rawPath, "/{$}") {
		base := strings.TrimSuffix(rawPath, "{$}")
		return method, host, []string{replaceWildcards(base, cc.freshSeg)}
	}

	isSubtree := strings.HasSuffix(rawPath, "/")
	prefix := rawPath
	if isSubtree {
		prefix = strings.TrimSuffix(rawPath, "/")
	} else if i := strings.LastIndexByte(rawPath, '/'); i >= 0 {
		last := rawPath[i+1:]
		if len(last) > 5 && last[0] == '{' && strings.HasSuffix(last, "...}") {
			isSubtree = true
			prefix = rawPath[:i]
		}
	}

	if !isSubtree {
		return method, host, []string{replaceWildcards(rawPath, cc.freshSeg)}
	}

	prefix = replaceWildcards(prefix, cc.freshSeg)
	paths = make([]string, 0, 1+2*(cc.maxRuleDepth+1))
	paths = append(paths, prefix+"/")
	for k := 1; k <= cc.maxRuleDepth+1; k++ {
		tail := strings.Repeat("/"+cc.freshSeg, k)
		paths = append(paths, prefix+tail, prefix+tail+"/")
	}
	return method, host, paths
}

func replaceWildcards(rawPath, freshSeg string) string {
	segs := strings.Split(rawPath, "/")
	for i, seg := range segs {
		if len(seg) > 2 && seg[0] == '{' && seg[len(seg)-1] == '}' {
			segs[i] = freshSeg
		}
	}
	return strings.Join(segs, "/")
}

func patternSegmentDepth(pattern string) int {
	pathPart := strings.TrimSpace(pattern)
	if _, after, ok := strings.Cut(pathPart, " "); ok {
		pathPart = strings.TrimSpace(after)
	}
	if idx := strings.IndexByte(pathPart, '/'); idx >= 0 {
		pathPart = pathPart[idx:]
	}
	depth := 0
	for _, seg := range strings.Split(pathPart, "/") {
		if seg != "" && seg != "{$}" {
			depth++
		}
	}
	return depth
}

// Init prepares operational runtime state (trusted proxy prefixes, identity
// headers) and opens the SQL database if configured via Driver/ConnStr.
// Rules and roles must already have been compiled by [HandleMeta].
func (c *DotAuthzConfig) Init(ctx context.Context) error {
	c.trustedPrefixes = nil
	c.closeOnce = nil

	c.userHeader = c.UserHeader
	if c.userHeader == "" {
		c.userHeader = DefaultUserHeader
	}

	for _, entry := range c.TrustedProxies {
		p, err := parseProxyPrefix(entry)
		if err != nil {
			return fmt.Errorf("dotauthz: invalid trusted_proxies entry %q: %w", entry, err)
		}
		c.trustedPrefixes = append(c.trustedPrefixes, p)
	}

	if c.DB == nil && (c.Driver != "" || c.ConnStr != "") {
		if c.Driver == "" || c.ConnStr == "" {
			return fmt.Errorf("dotauthz: both driver and connstr are required when configuring SQL")
		}
		db, err := sql.Open(c.Driver, c.ConnStr)
		if err != nil {
			return fmt.Errorf("dotauthz: failed to open database (%s): %w", c.Driver, err)
		}
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			return fmt.Errorf("dotauthz: failed to ping database: %w", err)
		}
		c.DB = db
		c.closeOnce = sync.OnceValue(db.Close)
	}
	if c.needsDB && c.DB == nil {
		return fmt.Errorf("dotauthz: rule uses query/role_query but no SQL database (driver/connstr or DB) is configured")
	}

	return nil
}

// Close releases the SQL connection if it was opened by Init.
func (c *DotAuthzConfig) Close() error {
	if c.closeOnce != nil {
		return c.closeOnce()
	}
	return nil
}

// Wrap returns an http.Handler that enforces authorization before next runs.
// Unmatched or explicitly denied routes fail closed (401 for anonymous, 403 for
// authenticated). Backend/query errors fail closed with 500.
func (c *DotAuthzConfig) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := c.extractIdentity(r)
		allowed, err := c.authorizeURL(r.Context(), r.Method, r.Host, r.URL, id)
		if err != nil {
			xtemplate.Logger(r.Context()).Error("dotauthz: authorization check failed",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Any("error", err),
			)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if !allowed {
			if id.user == "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			} else {
				http.Error(w, "forbidden", http.StatusForbidden)
			}
			return
		}
		ctx := context.WithValue(r.Context(), identityCtxKey{cfg: c}, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Value constructs the per-request *DotAuthz value for templates.
func (c *DotAuthzConfig) Value(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, _ := r.Context().Value(identityCtxKey{cfg: c}).(identity)
	return &DotAuthz{
		User:  id.user,
		Roles: id.roles,
		host:  r.Host,
		ctx:   r.Context(),
		cfg:   c,
	}, nil
}

func (c *DotAuthzConfig) extractIdentity(r *http.Request) identity {
	if !c.isTrustedProxy(r.RemoteAddr) {
		return identity{}
	}
	// Reject ambiguous multi-line user headers (fail closed).
	vals := r.Header.Values(c.userHeader)
	if len(vals) != 1 {
		return identity{}
	}
	user := strings.TrimSpace(vals[0])
	if user == "" {
		return identity{}
	}

	var rawRoles []string
	if c.RolesHeader != "" {
		roleVals := r.Header.Values(c.RolesHeader)
		if len(roleVals) > 1 {
			// Reject ambiguous multi-line roles headers (fail closed, matching UserHeader).
			return identity{}
		}
		if len(roleVals) == 1 {
			for _, part := range strings.Split(roleVals[0], ",") {
				if role := strings.TrimSpace(part); role != "" {
					rawRoles = append(rawRoles, role)
				}
			}
		}
	}
	rawRoles = append(rawRoles, c.UserRoles[user]...)

	return identity{
		user:  user,
		roles: c.expandRoles(rawRoles),
	}
}

func (c *DotAuthzConfig) isTrustedProxy(remoteAddr string) bool {
	if len(c.trustedPrefixes) == 0 || remoteAddr == "" {
		return false
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range c.trustedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (c *DotAuthzConfig) expandRoles(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	var out []string
	add := func(r string) {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for _, r := range raw {
		add(r)
		for implied := range c.roleClosure[r] {
			add(implied)
		}
	}
	slices.Sort(out)
	return out
}

func (c *DotAuthzConfig) authorize(ctx context.Context, method, host, rawPath string, id identity) (bool, error) {
	if method == "" {
		return false, fmt.Errorf("dotauthz: empty HTTP method")
	}
	if !strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "//") {
		return false, fmt.Errorf("dotauthz: path %q must start with a single '/'", rawPath)
	}
	u, err := url.ParseRequestURI(rawPath)
	if err != nil {
		return false, fmt.Errorf("dotauthz: invalid path %q: %w", rawPath, err)
	}
	if u.Host != "" || u.Scheme != "" {
		return false, fmt.Errorf("dotauthz: path %q must not contain scheme or host", rawPath)
	}
	return c.authorizeURL(ctx, strings.ToUpper(method), host, u, id)
}

func isCanonicalAuthzURL(u *url.URL) bool {
	if u == nil || !strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, `\`) {
		return false
	}
	if u.RawPath != "" && hasEncodedSeparator(u.RawPath) {
		return false
	}
	clean := path.Clean(u.Path)
	if u.Path != "/" && strings.HasSuffix(u.Path, "/") {
		clean += "/"
	}
	return clean == u.Path
}

func hasEncodedSeparator(raw string) bool {
	for i := 0; i+2 < len(raw); i++ {
		if raw[i] != '%' {
			continue
		}
		if raw[i+1] == '2' && (raw[i+2] == 'f' || raw[i+2] == 'F') {
			return true
		}
		if raw[i+1] == '5' && (raw[i+2] == 'c' || raw[i+2] == 'C') {
			return true
		}
	}
	return false
}

func (c *DotAuthzConfig) authorizeURL(ctx context.Context, method, host string, u *url.URL, id identity) (bool, error) {
	if c.mux == nil {
		return false, fmt.Errorf("dotauthz: provider not initialized")
	}
	if !isCanonicalAuthzURL(u) {
		return false, nil
	}
	evalPath := u.Path
	cleanURL := &url.URL{Path: evalPath, RawQuery: u.RawQuery}
	var mw matchWriter
	req := http.Request{
		Method: method,
		Host:   host,
		URL:    cleanURL,
	}
	c.mux.ServeHTTP(&mw, &req)
	if mw.rule == nil && mw.status >= 300 && mw.status < 400 && !strings.HasSuffix(evalPath, "/") {
		// ServeMux redirects slashless directory requests (e.g. /sub -> /sub/ for
		// GET /sub/{$}). Authorize against the canonical trailing-slash target so
		// allowed callers receive the redirect while unauthorized callers get 401/403.
		evalPath += "/"
		mw = matchWriter{}
		req.URL = &url.URL{Path: evalPath, RawQuery: u.RawQuery}
		c.mux.ServeHTTP(&mw, &req)
	}
	if mw.rule == nil {
		// Default deny.
		return false, nil
	}
	rule := mw.rule
	if rule.deny {
		return false, nil
	}
	if rule.public {
		return true, nil
	}
	if id.user == "" {
		return false, nil
	}
	if rule.anyAuth {
		return true, nil
	}
	for _, role := range id.roles {
		if rule.allowSet[role] {
			return true, nil
		}
	}

	if rule.query != "" {
		args := bindParams(rule.params, id.user, method, evalPath, mw.pathValues)
		ok, err := c.evalBoolQuery(ctx, rule.query, args)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}

	if rule.roleQuery != "" {
		args := bindParams(rule.params, id.user, method, evalPath, mw.pathValues)
		ok, err := c.evalRoleQuery(ctx, rule.roleQuery, args, rule.allowSet)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}

	if rule.useCheck && c.Check != nil {
		req := CheckRequest{
			User:       id.user,
			Roles:      slices.Clone(id.roles),
			Method:     method,
			Path:       evalPath,
			Pattern:    rule.pattern,
			PathValues: mw.pathValues,
		}
		ok, err := c.Check(ctx, req)
		if err != nil || ok {
			return ok, err
		}
	}

	return false, nil
}

func bindParams(paramNames []string, user, method, rawPath string, pathValues map[string]string) []any {
	args := make([]any, len(paramNames))
	for i, name := range paramNames {
		switch name {
		case "user":
			args[i] = user
		case "method":
			args[i] = strings.ToUpper(method)
		case "path":
			args[i] = rawPath
		default:
			args[i] = pathValues[name]
		}
	}
	return args
}

func (c *DotAuthzConfig) evalBoolQuery(ctx context.Context, query string, args []any) (bool, error) {
	rows, err := c.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("dotauthz: query failed: %w", err)
	}
	defer func() { _ = rows.Close() }()

	if !rows.Next() {
		return false, rows.Err()
	}
	var val any
	if err := rows.Scan(&val); err != nil {
		return false, fmt.Errorf("dotauthz: scan failed: %w", err)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return isTruthy(val), nil
}

func (c *DotAuthzConfig) evalRoleQuery(ctx context.Context, query string, args []any, allowSet map[string]bool) (bool, error) {
	rows, err := c.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("dotauthz: role_query failed: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var role sql.NullString
		if err := rows.Scan(&role); err != nil {
			return false, fmt.Errorf("dotauthz: role_query scan failed: %w", err)
		}
		if !role.Valid || role.String == "" {
			continue
		}
		for _, expanded := range c.expandRoles([]string{role.String}) {
			if allowSet[expanded] {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

func isTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int:
		return x != 0
	case int8:
		return x != 0
	case int16:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case uint:
		return x != 0
	case uint8:
		return x != 0
	case uint16:
		return x != 0
	case uint32:
		return x != 0
	case uint64:
		return x != 0
	case float32:
		return x != 0
	case float64:
		return x != 0
	case string:
		s := strings.TrimSpace(x)
		if s == "" || strings.EqualFold(s, "false") || strings.EqualFold(s, "f") || strings.EqualFold(s, "no") || strings.EqualFold(s, "off") {
			return false
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f != 0
		}
		return true
	case []byte:
		return isTruthy(string(x))
	default:
		return false
	}
}

// DotAuthz is exposed to templates as the configured dot field (e.g. {{.Authz}}).
type DotAuthz struct {
	// User is the authenticated user ID, or "" if anonymous / untrusted proxy.
	User string
	// Roles are the user's effective static roles (expanded through the role hierarchy).
	Roles []string

	host string
	ctx  context.Context
	cfg  *DotAuthzConfig
}

// HasRole reports whether the current user holds role (directly or via role
// hierarchy).
func (a *DotAuthz) HasRole(role string) bool {
	if a == nil {
		return false
	}
	return slices.Contains(a.Roles, role)
}

// Can reports whether the current user is authorized to perform method on path,
// using the exact same rules, role hierarchy, and SQL/hook checks enforced by
// the HTTP middleware.
func (a *DotAuthz) Can(method, path string) (bool, error) {
	if a == nil || a.cfg == nil {
		return false, nil
	}
	return a.cfg.authorize(a.ctx, method, a.host, path, identity{user: a.User, roles: a.Roles})
}

// Require verifies that the current user is authorized for method on path.
// Returns "" on success, or an [xtemplate.StatusError] (401 for anonymous, 403
// for authenticated) on denial so buffered template handlers emit the right
// HTTP status code.
func (a *DotAuthz) Require(method, path string) (string, error) {
	ok, err := a.Can(method, path)
	if err != nil {
		return "", err
	}
	if !ok {
		if a == nil || a.User == "" {
			return "", fmt.Errorf("unauthorized: %w", xtemplate.StatusError(http.StatusUnauthorized))
		}
		return "", fmt.Errorf("forbidden: %w", xtemplate.StatusError(http.StatusForbidden))
	}
	return "", nil
}

func parseProxyPrefix(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		if p.Addr().Is4In6() {
			if p.Bits() < 96 {
				return netip.Prefix{}, fmt.Errorf("IPv4-mapped IPv6 prefix %q must have prefix length >= 96", s)
			}
			return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96), nil
		}
		return p, nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func buildRoleClosure(roles map[string][]string) map[string]map[string]bool {
	closure := make(map[string]map[string]bool, len(roles))
	for role := range roles {
		visited := make(map[string]bool)
		var walk func(string)
		walk = func(cur string) {
			for _, child := range roles[cur] {
				if !visited[child] {
					visited[child] = true
					walk(child)
				}
			}
		}
		walk(role)
		closure[role] = visited
	}
	return closure
}

// extractWildcards extracts named "{param}" and "{param...}" wildcard names
// from a Go 1.22+ ServeMux pattern in order, ignoring the exact-end "{$}" marker.
func extractWildcards(pattern string) []string {
	pathPart := pattern
	if _, after, ok := strings.Cut(pattern, " "); ok {
		pathPart = strings.TrimSpace(after)
	}
	if idx := strings.IndexByte(pathPart, '/'); idx >= 0 {
		pathPart = pathPart[idx:]
	}
	var names []string
	for _, seg := range strings.Split(pathPart, "/") {
		if len(seg) > 2 && seg[0] == '{' && seg[len(seg)-1] == '}' {
			inner := seg[1 : len(seg)-1]
			if inner == "$" {
				continue
			}
			inner = strings.TrimSuffix(inner, "...")
			if inner != "" {
				names = append(names, inner)
			}
		}
	}
	return names
}

func catchPanic(desc string, fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("dotauthz: %s: %v", desc, r)
		}
	}()
	fn()
	return nil
}
