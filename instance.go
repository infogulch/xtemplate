package xtemplate

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/felixge/httpsnoop"
	"github.com/infogulch/xtemplate/internal/analyze"
	"github.com/spf13/afero"

	"github.com/google/uuid"
	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/minify/v2/css"
	"github.com/tdewolff/minify/v2/html"
	"github.com/tdewolff/minify/v2/js"
	"github.com/tdewolff/minify/v2/svg"
)

// Instance is a configured, immutable, xtemplate request handler ready to
// execute templates and serve static files in response to http requests.
//
// The only way to create a valid Instance is to call the [Config.Instance]
// method. Configuration of an Instance is intended to be immutable. Instead of
// mutating a running Instance, build a new Instance from a modified Config and
// swap them.
//
// See also [Server] which manages instances and enables reloading them.
type Instance struct {
	id      int64
	handler http.Handler

	config Config

	files     map[string]*fileInfo
	templates *template.Template
	funcs     template.FuncMap

	bufferDot  dot
	flusherDot dot

	stats  InstanceStats
	routes []Route

	closeOnce func() error

	// inflight counts requests that have entered ServeHTTP and not yet returned.
	// Enter is add-then-check-cancel (no mutex); see waitInFlight.
	inflight atomic.Int64
}

// Instance creates a new *Instance from the given config.
// Requires a resolved template FS ([WithTemplateFS] / [WithTemplateDir]).
// Controller and ControllerRaw must be nil. Owned slices are cloned.
func (config Config) Instance() (_ *Instance, err error) {
	config.SetDefaults()
	config.cloneSlices()

	if config.Controller != nil || len(config.ControllerRaw) != 0 {
		return nil, errors.Join(
			fmt.Errorf("xtemplate: Instance does not accept Controller/ControllerRaw; use Server, or clear them and set WithTemplateFS/WithTemplateDir"),
			onCloseFunc(&config.onClose)(),
		)
	}
	if config.TemplateFS == nil {
		return nil, errors.Join(
			fmt.Errorf("xtemplate: Instance requires a template FS (WithTemplateFS or WithTemplateDir); use Server for controllers"),
			onCloseFunc(&config.onClose)(),
		)
	}

	return config.buildInstance()
}

// Check validates templates, routes, plugins, and config without running
// plugin Initializers or INIT templates (safe for offline CI and editors).
// Forces Minify to false so diagnostics report original file and line numbers.
func (config Config) Check() (err error) {
	config.SetDefaults()
	config.cloneSlices()
	noMinify := false
	config.Minify = &noMinify

	handedOff := false
	defer func() {
		if !handedOff && err != nil {
			err = errors.Join(err, onCloseFunc(&config.onClose)())
		}
	}()

	if errs := validatePrecompress(config.Precompress); len(errs) > 0 {
		return errs[0]
	}
	config.Precompress = nil

	if err := config.resolveOfflineTemplateFS("Check"); err != nil {
		return err
	}

	handedOff = true
	inst, err := config.build(true)
	if err != nil {
		return err
	}
	return inst.Close()
}

func (c *Config) resolveOfflineTemplateFS(caller string) error {
	if c.TemplateFS != nil {
		c.Controller = nil
		c.ControllerRaw = nil
		return nil
	}
	if _, err := c.materializeController(""); err != nil {
		return err
	}
	ctrl := c.Controller
	c.Controller = nil
	c.ControllerRaw = nil
	opts, err := ctrl.Init(c.Ctx, c.Logger)
	if err != nil {
		return fmt.Errorf("xtemplate: controller init: %w", err)
	}
	if _, err := c.Options(opts...); err != nil {
		return err
	}
	if c.TemplateFS == nil {
		return fmt.Errorf("xtemplate: %s requires a local template FS (pass --template-dir / WithTemplateDir, or use an os/watchfs controller)", caller)
	}
	return nil
}

func validatePrecompress(encodings []string) []error {
	var errs []error
	for _, enc := range encodings {
		if _, ok := encodingExts[enc]; !ok {
			errs = append(errs, fmt.Errorf("unsupported encoding: %s", enc))
		}
	}
	return errs
}

func buildCrossOrigin(cfg CrossOriginConfig) (*http.CrossOriginProtection, []error) {
	if cfg.Disabled {
		return nil, nil
	}
	cop := http.NewCrossOriginProtection()
	var errs []error
	for _, origin := range cfg.TrustedOrigins {
		if err := cop.AddTrustedOrigin(origin); err != nil {
			errs = append(errs, fmt.Errorf("xtemplate: invalid trusted origin %q: %w", origin, err))
		}
	}
	for _, pattern := range cfg.InsecureBypassPatterns {
		if err := analyze.Catch("invalid insecure bypass pattern", func() { cop.AddInsecureBypassPattern(pattern) }); err != nil {
			errs = append(errs, fmt.Errorf("xtemplate: invalid insecure bypass pattern %q: %w", pattern, err))
		}
	}
	return cop, errs
}

func (c *Config) buildFuncMap() template.FuncMap {
	funcs := template.FuncMap{}
	// Native Sprout registries (pipeline-friendly signatures, real error returns).
	// Notices for Sprout's own deprecated aliases (e.g. fromJson -> fromJSON) log
	// to the instance logger.
	maps.Copy(funcs, newSproutHandler(c.Logger).Build())
	maps.Copy(funcs, xtemplateFuncs)
	for _, extra := range c.FuncMaps {
		maps.Copy(funcs, extra)
	}
	return funcs
}

type resolvedPlugins struct {
	builtins     []Plugin
	user         []Plugin
	dotProviders []DotProvider
	middlewares  []Middleware
	metaHandlers []MetaHandler
	dcInstance   dotXProvider
	dcReq        dotReqProvider
	dcVars       dotVarsProvider
	dcResp       dotRespProvider
	dcFlush      *dotFlushProvider
}

func resolveInstancePlugins(inst *Instance) (*resolvedPlugins, error) {
	rp := &resolvedPlugins{
		dcInstance: dotXProvider{inst},
		dcFlush:    &dotFlushProvider{},
	}
	rp.builtins = []Plugin{rp.dcInstance, rp.dcReq, rp.dcVars, rp.dcResp, rp.dcFlush}

	rawPlugins, err := resolvePlugins(inst.config.PluginsRaw)
	if err != nil {
		return nil, err
	}
	goPlugins, err := materializeFactories(inst.config.Plugins)
	if err != nil {
		return nil, err
	}
	rp.user = append(rawPlugins, goPlugins...)

	seen := map[string]bool{
		rp.dcInstance.FieldName(): true,
		rp.dcReq.FieldName():      true,
		rp.dcVars.FieldName():     true,
		rp.dcResp.FieldName():     true,
		rp.dcFlush.FieldName():    true,
	}
	for _, p := range rp.user {
		dp, isDot := p.(DotProvider)
		mw, isMW := p.(Middleware)
		mh, isMeta := p.(MetaHandler)
		_, isInit := p.(Initializer)
		_, isClose := p.(Closer)
		if !isDot && !isMW && !isMeta && !isInit && !isClose {
			return nil, fmt.Errorf("xtemplate: plugin %T implements no capability interfaces (DotProvider, Middleware, MetaHandler, Initializer, Closer)", p)
		}
		if isDot {
			name := dp.FieldName()
			if err := validatePluginFieldName(name); err != nil {
				return nil, fmt.Errorf("dot provider %T: %w", p, err)
			}
			if seen[name] {
				return nil, fmt.Errorf("dot field name '%s' is used more than once", name)
			}
			seen[name] = true
			rp.dotProviders = append(rp.dotProviders, dp)
		}
		if isMW {
			rp.middlewares = append(rp.middlewares, mw)
		}
		if isMeta {
			rp.metaHandlers = append(rp.metaHandlers, mh)
		}
	}
	return rp, nil
}

func (rp *resolvedPlugins) makeDots() (bufferDot, flusherDot dot, err error) {
	// Builtin order: {X, Req, Vars} + configured dot providers + {Resp | Flush}.
	common := []DotProvider{rp.dcInstance, rp.dcReq, rp.dcVars}
	if bufferDot, err = makeDot(slices.Concat(common, rp.dotProviders, []DotProvider{rp.dcResp})); err != nil {
		return dot{}, dot{}, fmt.Errorf("failed to build buffer dot: %w", err)
	}
	if flusherDot, err = makeDot(slices.Concat(common, rp.dotProviders, []DotProvider{rp.dcFlush})); err != nil {
		return dot{}, dot{}, fmt.Errorf("failed to build flusher dot: %w", err)
	}
	return bufferDot, flusherDot, nil
}

// invokeOnClose runs onClose callbacks in reverse order (same as Instance.Close).
func onCloseFunc(fns *[]func() error) func() error {
	return func() (err error) {
		for _, fn := range slices.Backward(*fns) {
			err = errors.Join(err, fn())
		}
		return
	}
}

// buildInstance builds an Instance from an already-resolved config.
// Callers must ensure TemplateFS is set and Controller / ControllerRaw are nil.
func (config *Config) buildInstance() (*Instance, error) {
	return config.build(false)
}

func (config *Config) build(checkOnly bool) (_ *Instance, err error) {
	start := time.Now()

	inst := &Instance{
		config: *config,
		id:     nextInstanceIdentity.Add(1),
	}
	// Clone onClose so plugin Closer appends during this build stay on this instance.
	inst.config.onClose = slices.Clone(inst.config.onClose)
	inst.closeOnce = sync.OnceValue(onCloseFunc(&inst.config.onClose))
	defer func() {
		if err != nil {
			err = errors.Join(err, inst.closeOnce())
		}
	}()

	if inst.config.Controller != nil || len(inst.config.ControllerRaw) != 0 {
		return nil, fmt.Errorf("xtemplate: Controller cannot be set when building an instance (WithController is rejected on Reload)")
	}
	if inst.config.TemplateFS == nil {
		return nil, fmt.Errorf("xtemplate: internal: buildInstance called without TemplateFS")
	}

	inst.config.Logger = inst.config.Logger.With(slog.Int64("instance", inst.id))
	inst.config.Logger.Info("initializing")
	inst.files = make(map[string]*fileInfo)

	if len(inst.config.Precompress) > 0 {
		if errs := validatePrecompress(inst.config.Precompress); len(errs) > 0 {
			return nil, errs[0]
		}
		tempdir, err := os.MkdirTemp("", "xtemplate-precompress-*")
		if err != nil {
			return nil, fmt.Errorf("failed to create temp dir for pre-compressed files: %w", err)
		}
		// Remove after drain/Close to avoid race with in-flight static serves
		inst.config.onClose = append(inst.config.onClose, func() error {
			return os.RemoveAll(tempdir)
		})
		overlay := afero.NewBasePathFs(afero.NewOsFs(), tempdir)
		inst.config.TemplateFS = afero.NewCopyOnWriteFs(inst.config.TemplateFS, overlay)
	}

	inst.funcs = inst.config.buildFuncMap()
	// Funcs must be installed before any parse trees are added to the set.
	inst.templates = template.New(".").Delims(inst.config.LDelim, inst.config.RDelim).Funcs(inst.funcs)

	build := &builder{
		Instance:      inst,
		router:        http.NewServeMux(),
		templateKinds: make(map[string]analyze.DotKind),
	}

	if build.config.Minify != nil && *build.config.Minify {
		m := minify.New()
		m.Add("text/css", &css.Minifier{})
		m.Add("image/svg+xml", &svg.Minifier{})
		m.Add("text/html", &html.Minifier{
			TemplateDelims: [...]string{build.config.LDelim, build.config.RDelim},
		})
		m.AddRegexp(regexp.MustCompile("^(application|text)/(x-)?(java|ecma)script$"), &js.Minifier{})
		build.m = m
	}

	if err := fs.WalkDir(afero.NewIOFS(build.config.TemplateFS), ".", func(path_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Don't walk hidden dirs (e.g. .git) which often hold sensitive or junk files.
		if d.IsDir() {
			if name := d.Name(); name != "." && strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path_, build.config.TemplateExtension) {
			err = build.addTemplateHandler(path_)
		} else {
			// Do not serve hidden basenames as static routes (e.g. .env,
			// config/.htpasswd). Aligns with path templates, which parse hidden
			// files into the namespace but register no file-based GET route.
			if base := path.Base(path_); len(base) > 0 && base[0] == '.' {
				return nil
			}
			err = build.addStaticFileHandler(path_)
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("error scanning files: %w", err)
	}

	for _, route := range build.config.Handlers {
		pattern, handler := route.Pattern, route.Handler
		if err := analyze.Catch(fmt.Sprintf("add custom handler to servemux '%s'", pattern), func() { build.router.Handle(pattern, handler) }); err != nil {
			return nil, err
		}
		build.routes = append(build.routes, Route{pattern, handler})
		build.routeInfos = append(build.routeInfos, RouteInfo{Pattern: pattern})
		build.stats.Routes += 1
	}

	rp, err := resolveInstancePlugins(build.Instance)
	if err != nil {
		return nil, err
	}

	// Dispatch routes and top-level {{meta}} declarations before Init (runs
	// in both Instance and Check so meta syntax and route coverage validate
	// offline). Fail closed if any meta name in templates goes unclaimed.
	claimedMeta := make(map[string]bool)
	for _, mh := range rp.metaHandlers {
		handled, err := mh.HandleMeta(cloneRouteInfos(build.routeInfos))
		if err != nil {
			return nil, fmt.Errorf("failed to handle meta for plugin %s: %w", pluginName(mh), err)
		}
		for _, name := range handled {
			claimedMeta[name] = true
		}
	}
	for _, ri := range build.routeInfos {
		for _, m := range ri.Meta {
			if !claimedMeta[m.Name] {
				if ri.Pattern != "" {
					return nil, fmt.Errorf("xtemplate: unhandled meta %q on route %q (%s): no configured plugin claims it", m.Name, ri.Pattern, ri.Path)
				}
				return nil, fmt.Errorf("xtemplate: unhandled meta %q in %s: no configured plugin claims it", m.Name, ri.Path)
			}
		}
	}

	if !checkOnly {
		// Process all plugins for initialization and closing.
		for _, p := range slices.Concat(rp.builtins, rp.user) {
			if di, ok := p.(Initializer); ok {
				start := time.Now()
				err := di.Init(build.config.Ctx)
				build.config.Logger.Debug("initialized plugin", "name", pluginName(p), "type", reflect.TypeOf(p).String(), "duration", time.Since(start))
				if err != nil {
					return nil, fmt.Errorf("failed to initialize plugin %s: %w", pluginName(p), err)
				}
			}
			// Any plugin that implements Closer is added to the close list after initialization.
			if dc, ok := p.(Closer); ok {
				inst.config.onClose = append(inst.config.onClose, func() error {
					err := dc.Close()
					if err != nil {
						err = fmt.Errorf("failed to close plugin %s (%T): %w", pluginName(p), p, err)
					}
					return err
				})
			}
		}
	}

	inst.config.onClose = append(inst.config.onClose, func() error {
		if n := inst.inflight.Load(); n > 0 {
			inst.config.Logger.Warn("closing instance with unresolved requests",
				slog.Int64("instance", inst.id),
				slog.Int64("inflight", n),
			)
		}
		return nil
	})

	if build.bufferDot, build.flusherDot, err = rp.makeDots(); err != nil {
		return nil, err
	}

	if err := analyze.ValidateTemplates(build.templates, build.funcs, build.templateKinds, build.bufferDot.typ, build.flusherDot.typ); err != nil {
		return nil, err
	}

	// Validate CrossOrigin config (and wrap router when not checkOnly).
	var h http.Handler = build.router
	if !checkOnly && len(rp.middlewares) > 0 {
		// Record r.Pattern on requestState inside the middleware chain so
		// middlewares that clone *http.Request via r.WithContext do not hide
		// the matched ServeMux pattern from Instance.ServeHTTP's access log.
		mux := build.router
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mux.ServeHTTP(w, r)
			if st, ok := r.Context().Value(requestStateKey{}).(*requestState); ok && st != nil {
				st.pattern = r.Pattern
			}
		})
		// Wrap router with Middleware plugins in config slice order (first = outermost),
		// keeping CrossOriginProtection at the outer edge outside the plugin list.
		for _, mw := range slices.Backward(rp.middlewares) {
			wrapped := mw.Wrap(h)
			if wrapped == nil {
				return nil, fmt.Errorf("xtemplate: middleware plugin %T Wrap returned nil handler", mw)
			}
			h = wrapped
		}
	}
	cop, copErrs := buildCrossOrigin(build.config.CrossOrigin)
	if len(copErrs) > 0 {
		return nil, copErrs[0]
	}
	if cop != nil {
		build.handler = cop.Handler(h)
	} else {
		build.handler = h
	}

	if checkOnly {
		return build.Instance, nil
	}

	{
		// Invoke all initialization templates (any template whose name starts
		// with "INIT ") in deterministic (file path, declaration offset) order,
		// threading the instance context and logger so slow queries remain
		// cancellable on Shutdown.
		var initTmpls []*template.Template
		for _, tmpl := range build.templates.Templates() {
			if strings.HasPrefix(tmpl.Name(), "INIT ") {
				initTmpls = append(initTmpls, tmpl)
			}
		}
		initTemplatePos := func(t *template.Template) (string, int) {
			if t.Tree == nil {
				return "", 0
			}
			pos := 0
			if t.Tree.Root != nil {
				pos = int(t.Tree.Root.Pos)
			}
			return t.Tree.ParseName, pos
		}
		slices.SortFunc(initTmpls, func(a, b *template.Template) int {
			aFile, aPos := initTemplatePos(a)
			bFile, bPos := initTemplatePos(b)
			return cmp.Or(
				cmp.Compare(aFile, bFile),
				cmp.Compare(aPos, bPos),
				cmp.Compare(a.Name(), b.Name()),
			)
		})
		initCtx := context.WithValue(build.config.Ctx, loggerKey, build.config.Logger)
		buf := new(bytes.Buffer)
		makeDot := func() (*pooledDot, error) {
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(initCtx, http.MethodGet, "/", nil)
			r, _ = attachRenderBuf(r, buf)
			return build.bufferDot.value(w, r)
		}
		cleanup := build.bufferDot.cleanup
		for _, tmpl := range initTmpls {
			buf.Reset()
			val, err := makeDot()
			if err != nil {
				return nil, fmt.Errorf("failed to initialize dot value: %w", err)
			}
			err = tmpl.Execute(buf, val.boxed)
			if err = cleanup(val, err); err != nil {
				return nil, fmt.Errorf("initialization template '%s' failed: %w", tmpl.Name(), err)
			}
			build.config.Logger.Debug("executed initialization template", slog.String("template_name", tmpl.Name()), slog.Int("rendered_len", buf.Len()))
			build.stats.InitializationTemplates += 1
		}
	}

	build.config.Logger.Info("instance loaded",
		slog.Duration("load_time", time.Since(start)),
		slog.Group("stats",
			slog.Int("routes", build.stats.Routes),
			slog.Int("templateFiles", build.stats.TemplateFiles),
			slog.Int("templateDefinitions", build.stats.TemplateDefinitions),
			slog.Int("initializationTemplates", build.stats.InitializationTemplates),
			slog.Int("staticFiles", build.stats.StaticFiles),
			slog.Int("staticFilesAlternateEncodings", build.stats.StaticFilesAlternateEncodings),
		))

	return build.Instance, nil
}

func pluginName(p Plugin) string {
	if dp, ok := p.(DotProvider); ok {
		return dp.FieldName()
	}
	return fmt.Sprintf("%T", p)
}

// Counter to assign a unique id to each instance of xtemplate created when
// calling Config.Instance(). This is intended to help distinguish logs from
// multiple instances in a single process.
var nextInstanceIdentity atomic.Int64

// Id returns the id of this instance which is unique in the current
// process. This differentiates multiple instances, as the instance id
// is attached to all logs generated by the instance with the attribute name
// `xtemplate.instance`.
func (x *Instance) ID() int64 {
	return x.id
}

// Close releases instance-scoped plugin resources ([Closer]), then runs
// [WithOnClose] callbacks. Invocations after the first return a memoized result
// and do not call [Closer.Close] or [WithOnClose] callbacks again.
//
// If requests are still in flight (grace period expired or Stop skipped drain),
// Close logs this as a warning.
func (x *Instance) Close() error {
	if x == nil {
		return nil
	}
	return x.closeOnce()
}

// Routes returns a copy of all the routes registered with this instance.
func (x *Instance) Routes() []Route {
	return slices.Clone(x.routes)
}

// Stats returns the instance build stats.
func (x *Instance) Stats() InstanceStats {
	return x.stats
}

var levelDebug2 slog.Level = slog.LevelDebug + 2

func (instance *Instance) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !instance.tryServeHTTP(w, r) {
		instance.config.Logger.Error("received request after xtemplate instance cancelled", slog.String("method", r.Method), slog.String("path", r.URL.Path))
		http.Error(w, "server stopped", http.StatusInternalServerError)
	}
}

// tryServeHTTP serves r on instance if it has not been cancelled, returning
// false without writing to w when the instance is already cancelled.
func (instance *Instance) tryServeHTTP(w http.ResponseWriter, r *http.Request) bool {
	// Add before cancel check ensures waitInFlight cannot observe inflight=0.
	instance.inflight.Add(1)
	if instance.config.Ctx.Err() != nil {
		instance.inflight.Add(-1)
		return false
	}
	defer instance.inflight.Add(-1)

	ctx := r.Context()
	state := &requestState{
		baseLog:      instance.config.Logger,
		baseCtx:      ctx,
		renderStatus: http.StatusOK,
	}
	r = r.WithContext(state)

	if instance.config.Logger.Enabled(state, slog.LevelDebug) {
		state.logger().LogAttrs(state, slog.LevelDebug, "serving request",
			slog.String("user-agent", r.Header.Get("User-Agent")),
			slog.String("method", r.Method),
			slog.String("requestPath", r.URL.Path),
		)
	}

	if instance.config.Logger.Enabled(state, levelDebug2) {
		metrics := httpsnoop.CaptureMetrics(instance.handler, w, r)
		state.logger().LogAttrs(state, levelDebug2, "request served",
			slog.Group("response",
				slog.Duration("duration", metrics.Duration),
				slog.Int("statusCode", metrics.Code),
				slog.Int64("bytes", metrics.Written),
				slog.String("pattern", cmp.Or(state.pattern, r.Pattern)),
			))
	} else {
		instance.handler.ServeHTTP(w, r)
	}
	return true
}

// waitInFlight blocks until inflight is 0 or ctx is done. Caller must cancel
// the instance context first: concurrent enters then bump the counter, see
// cancel, and decrement without running the handler. Retire is rare, so a
// short poll is enough (returns immediately when already idle).
func (instance *Instance) waitInFlight(ctx context.Context) {
	if instance == nil {
		return
	}
	if instance.inflight.Load() == 0 {
		return
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if instance.inflight.Load() == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type requestStateKey struct{}

// requestState carries per-request metadata (lazy request ID, lazy request-scoped
// logger, and buffered render state) in a single context value so the hot path
// avoids UUID generation, slog.Logger cloning, and extra Request.WithContext
// copies unless actually needed.
type requestState struct {
	baseLog *slog.Logger
	baseCtx context.Context

	ridOnce sync.Once
	rid     string

	handlerOnce sync.Once
	reqHandler  slog.Handler

	lazyLogOnce sync.Once
	lazyLog     *slog.Logger

	renderBuf    *bytes.Buffer
	renderStatus int
	flushing     bool
	pattern      string
}

// context.Context implementation on *requestState avoids an extra
// context.WithValue allocation per request while delegating everything else
// to baseCtx.
func (s *requestState) Deadline() (time.Time, bool) { return s.baseCtx.Deadline() }
func (s *requestState) Done() <-chan struct{}       { return s.baseCtx.Done() }
func (s *requestState) Err() error                  { return s.baseCtx.Err() }
func (s *requestState) Value(key any) any {
	if key == (requestStateKey{}) {
		return s
	}
	return s.baseCtx.Value(key)
}

func (s *requestState) requestID() string {
	s.ridOnce.Do(func() {
		if rid := requestIDFromContext(s.baseCtx); rid != "" {
			s.rid = rid
			return
		}
		if id, err := uuid.NewV7(); err == nil {
			s.rid = id.String()
		}
	})
	return s.rid
}

func (s *requestState) resolvedHandler() slog.Handler {
	s.handlerOnce.Do(func() {
		base := s.baseLog
		if base == nil {
			base = slog.Default()
		}
		s.reqHandler = base.Handler().WithAttrs([]slog.Attr{
			slog.Group("serve", slog.String("requestid", s.requestID())),
		})
	})
	return s.reqHandler
}

func (s *requestState) logger() *slog.Logger {
	if s.baseLog == nil {
		return slog.Default()
	}
	s.lazyLogOnce.Do(func() {
		s.lazyLog = slog.New(s)
	})
	return s.lazyLog
}

// slog.Handler implementation on *requestState: Enabled delegates directly to
// baseLog without generating a request ID; Handle/WithAttrs/WithGroup resolve
// the request-scoped handler lazily on first real log emission or derivation.
func (s *requestState) Enabled(ctx context.Context, level slog.Level) bool {
	return s.baseLog.Handler().Enabled(ctx, level)
}

func (s *requestState) Handle(ctx context.Context, r slog.Record) error {
	return s.resolvedHandler().Handle(ctx, r)
}

func (s *requestState) WithAttrs(attrs []slog.Attr) slog.Handler {
	return s.resolvedHandler().WithAttrs(attrs)
}

func (s *requestState) WithGroup(name string) slog.Handler {
	return s.resolvedHandler().WithGroup(name)
}

type requestIdType struct{}

var requestIdKey = requestIdType{}

func requestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if st, ok := ctx.Value(requestStateKey{}).(*requestState); ok && st != nil {
		return st.requestID()
	}
	// xtemplate request id
	if av := ctx.Value(requestIdKey); av != nil {
		if v, ok := av.(string); ok {
			return v
		}
	}
	// caddy request id
	if v := ctx.Value("vars"); v != nil {
		if mv, ok := v.(map[string]any); ok {
			if anyrid, ok := mv["uuid"]; ok {
				if rid, ok := anyrid.(string); ok {
					return rid
				}
			}
		}
	}
	return ""
}

func RequestID(ctx context.Context) string {
	return requestIDFromContext(ctx)
}

type loggerType struct{}

var loggerKey = loggerType{}

func Logger(ctx context.Context) *slog.Logger {
	if ctx != nil {
		if st, ok := ctx.Value(requestStateKey{}).(*requestState); ok && st != nil && st.baseLog != nil {
			if st.baseLog.Handler() == slog.DiscardHandler {
				return st.baseLog
			}
			return st.logger()
		}
		if log, ok := ctx.Value(loggerKey).(*slog.Logger); ok && log != nil {
			return log
		}
	}
	return slog.Default()
}

// LoggerIf returns the request-scoped logger and true when logging at level is
// enabled on ctx, or (nil, false) otherwise. Checking level against the base
// logger before constructing the lazy per-request wrapper avoids allocating on
// disabled hot paths.
func LoggerIf(ctx context.Context, level slog.Level) (*slog.Logger, bool) {
	if ctx != nil {
		if st, ok := ctx.Value(requestStateKey{}).(*requestState); ok && st != nil && st.baseLog != nil {
			if !st.baseLog.Enabled(ctx, level) {
				return nil, false
			}
			return st.logger(), true
		}
	}
	log := Logger(ctx)
	if !log.Enabled(ctx, level) {
		return nil, false
	}
	return log, true
}

func cloneRouteInfos(src []RouteInfo) []RouteInfo {
	out := make([]RouteInfo, len(src))
	for i, ri := range src {
		out[i] = RouteInfo{
			Pattern: ri.Pattern,
			Path:    ri.Path,
		}
		if len(ri.Meta) > 0 {
			out[i].Meta = make([]Meta, len(ri.Meta))
			for j, m := range ri.Meta {
				out[i].Meta[j] = Meta{
					Name: m.Name,
					Args: slices.Clone(m.Args),
				}
			}
		}
	}
	return out
}
