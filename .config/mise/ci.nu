#!/usr/bin/env nu
# CI and development tasks for xtemplate, invoked by mise (.config/mise/config.toml).

const EXAMPLES = [
    [name        port bin                 config];
    [hub         9000 xtemplate           true  ]
    [contacts    9001 xtemplate           true  ]
    [sse-chat    9002 xtemplate           true  ]
    [blog        9003 xtemplate           true  ]
    [filebrowser 9004 xtemplate           true  ]
    [embedded    9005 example-embedded    false ]
    [dotprovider 9006 example-dotprovider true  ]
    [datastar    9007 xtemplate           true  ]
    [authz       9008 xtemplate           true  ]
]
const PLATFORMS = [[os arch]; [linux amd64] [linux arm64] [darwin amd64] [darwin arm64] [windows amd64] [windows arm64]]

def root []: nothing -> string { $env.MISE_PROJECT_ROOT? | default (^git rev-parse --show-toplevel | str trim) }
def dist-dir []: nothing -> string { let d = (root | path join dist); mkdir $d; $d }
def test-dir []: nothing -> string { root | path join test }
def glob-base [dir: string]: nothing -> string { $dir | str replace --all '\' '/' }
def xt-bin [name: string]: nothing -> string {
    dist-dir | path join (if $nu.os-info.name == "windows" { $"($name).exe" } else { $name })
}

# Exact v* release tag, or "" on non-tag builds (leaving Go ReadBuildInfo fallback intact).
def xt-version []: nothing -> string {
    let r = (do { ^git -C (root) describe --tags --exact-match --match 'v*' } | complete)
    if $r.exit_code == 0 { $r.stdout | str trim } else { "" }
}

def xt-ldflags []: nothing -> string {
    let v = (xt-version)
    if ($v | is-empty) { "" } else { $"-X 'github.com/infogulch/xtemplate/app.version=($v)'" }
}

def xt-image-tags []: nothing -> list<string> {
    let v = (xt-version)
    let ver = if ($v | is-empty) { $"dev-(^git -C (root) rev-parse --short HEAD | str trim)" } else { $v }
    let latest = (^git -C (root) -c versionsort.suffix=- tag -l 'v*' --sort=-version:refname
        | lines | where { not ($in | str contains "-") } | get 0? | default "")
    let tags = [$"infogulch/xtemplate:($ver)"]
    if $ver == $latest { $tags | append "infogulch/xtemplate:latest" } else { $tags }
}

# Create a timestamped run dir under dist/_runs (leading `_` keeps `go test ./...` and
# `golangci-lint` from racing with run churn), maintain `latest-<tag>`, and keep 5 newest.
def new-run-dir [tag: string, --example: string = ""]: nothing -> string {
    let runs = (dist-dir | path join _runs)
    mkdir $runs
    let dir = ($runs | path join $"(date now | format date '%Y%m%d-%H%M%S')-($tag)-(random chars --length 4)")
    if ($example | is-not-empty) {
        cp -r (root | path join examples $example) $dir
        glob $"(glob-base $dir)/**/*.sqlite*" | each { |f| rm -f $f } | ignore
    } else {
        mkdir $dir
        for item in [templates data caddy.json config.json Caddyfile] { cp -r (test-dir | path join $item) $dir }
    }
    if $nu.os-info.name != "windows" { ^ln -sfn $dir ($runs | path join $"latest-($tag)") }
    glob $"(glob-base $runs)/[0-9]*-($tag)-*" | sort | reverse | skip 5 | each { |old| rm -rf $old } | ignore
    $dir
}

# Wait for a server on `:0` to log its bound port (matches xtemplate slog and Caddy JSON).
# 30s ceiling handles Windows CI cold-start / Defender scan contention under parallel tasks.
def wait-listen-port [log: string] {
    for _ in 1..300 {
        if ($log | path exists) {
            let m = (open --raw $log | parse --regex '(?:actual_address":"|address=)[^" \r\n]*:(?<port>[0-9]+)')
            if not ($m | is-empty) { return ($m | last | get port | into int) }
        }
        sleep 100ms
    }
    let body = if ($log | path exists) { open --raw $log | str trim } else { "" }
    let detail = if ($body | is-empty) { " (log empty or missing)" } else { $"\n($body)" }
    error make --unspanned { msg: $"server did not report a listen address in ($log)($detail)" }
}

# Wait for readiness on /, then run hurl tests (remapping hardcoded localhost:8080 to $port).
def run-hurl [port: int, tests_dir: string, report: string, retries: int = 10] {
    let probe = (^curl -fsS --retry $retries --retry-all-errors --retry-connrefused --retry-delay 1 $"http://localhost:($port)/" | complete)
    if $probe.exit_code != 0 {
        print -e $probe.stderr
        error make --unspanned { msg: $"readiness probe for port ($port) failed" }
    }
    mkdir $report
    ^hurl --continue-on-error --no-output --test --report-html $report --connect-to $"localhost:8080:localhost:($port)" ...(glob $"(glob-base $tests_dir)/tests/*.hurl")
}

# Spawn a server in $work, wait for its ephemeral port, run hurl, and always kill the job.
def serve-and-test [label: string, work: string, log: string, tests_dir: string, cmd: list<string>, --retries: int = 10] {
    let server = (job spawn { cd $work; ^($cmd | first) ...($cmd | skip 1) out+err> $log })
    let outcome = (try {
        let port = (wait-listen-port ($work | path join $log))
        run-hurl $port $tests_dir ($work | path join report) $retries
        "ok"
    } catch { |e| $e.msg })
    job kill $server
    if $outcome != "ok" { print -e $"($label) failed: ($outcome)"; exit 1 }
}

def example-row [name: string] {
    let m = ($EXAMPLES | where name == $name)
    if ($m | is-empty) { error make --unspanned { msg: $"unknown example: ($name)" } }
    $m | first
}

def cache-pairs [] {
    let home = $nu.home-dir
    let c = ($home | path join .cache xtemplate)
    [
        { live: ($home | path join .cache go-build),   saved: ($c | path join go-build) }
        { live: ($home | path join .local go pkg mod), saved: ($c | path join go pkg mod) }
        { live: (dist-dir | path join buildx-cache),   saved: ($c | path join buildx-cache) }
    ]
}

def replace-dir [src: string, dst: string] {
    if ($dst | path exists) {
        if $nu.os-info.name != "windows" { ^chmod -R u+w $dst }
        rm -rf $dst
    }
    mkdir ($dst | path dirname)
    ^cp -r $src $dst
}

def precache-deps [--race] {
    let flags = if $race { ["-race"] } else { [] }
    ^go build ...$flags std
    let pkgs = (^go list -deps -test -f '{{if and .Module (not .Module.Main) (not .ForTest)}}{{.ImportPath}}{{end}}' ./...
        | lines | where { ($in | str trim) != "" })
    if not ($pkgs | is-empty) { ^go build ...$flags ...$pkgs }
}

# ── Build tasks ───────────────────────────────────────────────────────────────

def "main build-cli" [] { cd (root); ^go build -ldflags (xt-ldflags) -o (xt-bin xtemplate) ./cmd/xtemplate }
def "main build-example" [name: string] { cd (root); ^go build -o (xt-bin $"example-($name)") $"./examples/($name)" }
def "main push-docker" [] { for tag in (xt-image-tags) { ^docker push $tag } }

def --wrapped "main build-caddy" [...extra: string] {
    let r = (root)
    let work = (dist-dir | path join _xcaddy)
    mkdir $work
    cd $work
    # Pin Go toolchain and Caddy version to match go.mod; run under _xcaddy so buildenv_* stays hidden from `go test ./...`.
    with-env { GOTOOLCHAIN: "local" } {
        (^xcaddy build v2.11.9
            --with $"github.com/infogulch/xtemplate=($r)"
            --with $"github.com/infogulch/xtemplate/caddy/standard=($r | path join caddy standard)"
            --with github.com/ncruces/go-sqlite3/driver
            --output (xt-bin caddy) ...$extra) e> (dist-dir | path join caddy.build.log)
    }
}

def "main build-docker" [--target: string = "", --cache-to: string = "", ...tags: string] {
    cd (root)
    let cache_src = (dist-dir | path join buildx-cache)
    let tag_list = if ($tags | is-empty) and ($target | is-empty) { xt-image-tags } else { $tags }
    let args = [
        ...(if ($cache_src | path exists) { ["--cache-from" $"type=local,src=($cache_src)"] } else { [] })
        "--build-arg" $"LDFLAGS=(xt-ldflags)"
        ...(if ($target | is-not-empty) { ["--target" $target] } else { [] })
        ...(if ($cache_to | is-not-empty) { ["--cache-to" $cache_to] } else { [] })
        ...($tag_list | each { |t| ["-t" $t] } | flatten)
    ]
    ^docker build -q ...$args .
}

def "main dist" [] {
    cd (root)
    let v = (xt-version)
    let ver = if ($v | is-empty) { ^git -C (root) describe --tags --always --match 'v*' | str trim } else { $v }
    # -w omits DWARF (avoids slow Mach-O post-edit on darwin, Go #12259); default buildmode keeps prebuild cache valid.
    let ldflags = $"-w (xt-ldflags)"
    print $"Building xtemplate ($ver) for all platforms..."
    for p in $PLATFORMS {
        let name = $"xtemplate-($p.arch)-($p.os)"
        let dir = (dist-dir | path join $name)
        let exe = if $p.os == "windows" { "xtemplate.exe" } else { "xtemplate" }
        print -n $"  ($name | fill --alignment left --width 28) building..."
        let start = (date now)
        rm -rf $dir; mkdir $dir
        with-env { GOOS: $p.os, GOARCH: $p.arch } { ^go build -ldflags $ldflags -o ($dir | path join $exe) ./cmd/xtemplate }
        ^cp README.md LICENSE $dir
        do { cd (dist-dir); ^zip -jqr6 $"($name)_($ver).zip" $name }
        let secs = ((((date now) - $start) / 1sec) | math round)
        print $" done \(($secs)s\)"
    }
    print $"Archives written to (dist-dir)/"
}

# ── Test & lint tasks ─────────────────────────────────────────────────────────

def "main gotest" [] {
    cd (root)
    let cover = (dist-dir | path join cover.out)
    ^go test -race $"-coverprofile=($cover)" ./...
    ^go tool cover $"-func=($cover)" | lines | last
}

def "main lint-nu" [] {
    cd (root)
    let files = (glob ".config/mise/**/*.nu")
    let bad = ($files | where { |f|
        let errs = (^nu --ide-check 1000 $f | lines | where { ($in | str trim) != "" } | each { from json }
            | where { $in.type? == "diagnostic" and $in.severity? == "Error" })
        if not ($errs | is-empty) { print -e $"($f):"; $errs | each { |d| print -e $"  ($d.message)" } }
        not ($errs | is-empty)
    })
    if not ($bad | is-empty) { print -e $"nu parse errors in ($bad | length) file\(s\)"; exit 1 }
    print $"checked ($files | length) nu files, no errors"
}

def "main run-hurl" [--port: int = 8080, --report: string = "dist/report"] { cd (root); run-hurl $port (test-dir) $report }

def "main test-cli" [] {
    serve-and-test test-cli (new-run-dir test-cli) xtemplate.log (test-dir) [(xt-bin xtemplate) --log-level -4 --config-file config.json --listen :0]
}

def "main test-caddy" [] {
    let caddy = (xt-bin caddy)
    let work = (new-run-dir test-caddy)
    let cfg = ($work | path join caddy.json)
    open --raw $cfg | str replace ':8082' ':0' | save -f $cfg
    serve-and-test "test-caddy (JSON)" $work caddy.log (test-dir) [$caddy run --config caddy.json]
    serve-and-test "test-caddy (Caddyfile)" (new-run-dir test-caddy-caddyfile) caddy.log (test-dir) [$caddy run --config Caddyfile]
}

def "main test-docker" [] {
    let work = (new-run-dir test-docker)
    let dataw = ($work | path join dataw)
    mkdir $dataw
    if $nu.os-info.name != "windows" { ^chmod 0777 $dataw }
    main build-docker --target test xtemplate-test
    do { ^docker rm -f xtemplate-test } | complete | ignore
    ^docker run -d --name xtemplate-test -p 80 -v $"($dataw):/app/dataw" xtemplate-test
    let outcome = (try {
        let port = (^docker port xtemplate-test 80 | lines | first | parse --regex ':(?<port>[0-9]+)' | last | get port | into int)
        run-hurl $port (test-dir) ($work | path join report)
        "ok"
    } catch { |e| $e.msg })
    do { ^docker logs xtemplate-test } out+err> ($work | path join docker.log)
    do { ^docker rm -f xtemplate-test } | complete | ignore
    if $outcome != "ok" { print -e $"test-docker failed: ($outcome)"; exit 1 }
}

def "main example" [name: string] {
    let ex = (example-row $name)
    cd (root | path join examples $name)
    ^(xt-bin $ex.bin) ...(if $ex.config { [--config-file config.json] } else { [] }) --listen $"127.0.0.1:($ex.port)"
}

def "main test-example" [name: string] {
    let ex = (example-row $name)
    let work = (new-run-dir $"example-($name)" --example $name)
    let cfg = if $ex.config { [--config-file config.json] } else { [] }
    serve-and-test $"test-example-($name)" $work server.log $work [(xt-bin $ex.bin) --log-level -4 ...$cfg --listen :0] --retries 30
}

# ── Prebuild cache & utility tasks ────────────────────────────────────────────

def "main prebuild-hash" []: nothing -> string {
    let r = (root)
    $"(^go version)\n(open --raw ($r | path join go.mod) | decode utf-8)(open --raw ($r | path join go.sum) | decode utf-8)" | hash sha256
}

def "main prebuild" [] {
    cd (root)
    let sum = (main prebuild-hash)
    # Progress goes to stderr so stdout carries only the final hash.
    let dl = ($"[(^go mod download -json | str trim | str replace --all --regex '\}\r?\n\{' '},{')]" | from json)
    let errs = ($dl | where { $in.Error? | is-not-empty } | each { |m| $"  failed: ($m.Path)@($m.Version): ($m.Error)" })
    if not ($errs | is-empty) { print -e ($errs | str join "\n"); exit 1 }
    let bytes = ($dl | get Zip? | compact | each { |z| ls $z | get 0.size } | math sum)
    print -e $"  downloaded ($dl | length) modules \(($bytes | into filesize))"
    for p in $PLATFORMS {
        print -e $"  pre-compiling deps for ($p.os)/($p.arch)"
        with-env { GOOS: $p.os, GOARCH: $p.arch } { precache-deps }
    }
    print -e "  pre-compiling deps for host (race)"
    precache-deps --race
    print -e "  pre-compiling caddy build (xcaddy)"
    main build-caddy | print -e
    print -e "  exporting docker build cache"
    main build-docker --target build --cache-to $"type=local,dest=(dist-dir)/buildx-cache,mode=max" | print -e
    print $sum
}

def "main prebuild-save" [] { for p in (cache-pairs) { replace-dir $p.live $p.saved } }

def "main prebuild-restore" [] {
    let c = ($nu.home-dir | path join .cache xtemplate)
    if not ($c | path exists) { error make --unspanned { msg: $"prebuild cache not found at ($c); run `mise run prebuild-save` first" } }
    for p in (cache-pairs) { if ($p.saved | path exists) { replace-dir $p.saved $p.live } }
}

def "main clean" [] {
    cd (root)
    ^go clean -cache -modcache
    let d = (dist-dir); rm -rf $d; mkdir $d
    let images = (^docker images --format "{{.Repository}}:{{.Tag}}" | lines | where { $in =~ "xtemplate" })
    if not ($images | is-empty) { do { ^docker rmi ...$images } | complete | ignore }
    ^docker builder prune -af
}

def "main push" [] {
    cd (root)
    let up = (^git rev-parse --abbrev-ref --symbolic-full-name '@{u}' | str trim)
    let parts = ($up | split row "/")
    if (do { ^git merge-base --is-ancestor $up HEAD } | complete | get exit_code) != 0 {
        print -e $"error: ($up) is not an ancestor of HEAD"; exit 1
    }
    for sha in (^git rev-list --reverse $"($up)..HEAD" | lines) {
        ^git push ($parts | first) $"($sha):refs/heads/($parts | skip 1 | str join '/')"
    }
}

def main [] {}
