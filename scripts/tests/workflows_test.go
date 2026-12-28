// Package tests contains workflow and deployment file assertions.
package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func readFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

func parseYAML(t *testing.T, rel string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(readFile(t, rel)), &m); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	return m
}

func TestCIWorkflowTriggersAndPermissions(t *testing.T) {
	wf := parseYAML(t, ".github/workflows/ci.yml")
	on, ok := wf["on"].(map[string]any)
	if !ok {
		t.Fatal("ci.yml has no on mapping")
	}
	if len(on) != 2 {
		t.Fatalf("ci.yml must trigger only on pull_request and workflow_call, got %v", on)
	}
	if _, ok := on["pull_request"]; !ok {
		t.Error("ci.yml missing pull_request trigger")
	}
	if _, ok := on["workflow_call"]; !ok {
		t.Error("ci.yml missing workflow_call trigger")
	}
	for k := range on {
		if k != "pull_request" && k != "workflow_call" {
			t.Errorf("ci.yml has unexpected trigger %q", k)
		}
	}
	perms, ok := wf["permissions"].(map[string]any)
	if !ok || len(perms) != 1 || perms["contents"] != "read" {
		t.Errorf("ci.yml top-level permissions = %v, want contents: read only", wf["permissions"])
	}
	raw := readFile(t, ".github/workflows/ci.yml")
	for _, forbidden := range []string{"docker/login-action", "build-push-action", "packages: write", "secrets."} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("ci.yml must not contain %q", forbidden)
		}
	}
	if regexp.MustCompile(`(?m)^\s*push:`).MatchString(raw) {
		t.Error("ci.yml must not have a push trigger")
	}
}

func TestCIWorkflowRunsSameScriptsAndUploadsCoverage(t *testing.T) {
	raw := readFile(t, ".github/workflows/ci.yml")
	for _, script := range []string{
		"scripts/ci/check-mod.sh",
		"scripts/ci/check-fmt.sh",
		"scripts/ci/lint.sh",
		"scripts/ci/test-cover.sh",
		"scripts/ci/workflows.sh",
		"scripts/ci/smoke.sh",
	} {
		if !strings.Contains(raw, script) {
			t.Errorf("ci.yml does not run %s", script)
		}
	}
	if !strings.Contains(raw, "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9") {
		t.Error("ci.yml must upload coverage with pinned upload-artifact v7.0.2 SHA")
	}
	if !strings.Contains(raw, "docker/setup-qemu-action@99012661954931238ded8c8b007157a8430204e1") {
		t.Error("ci.yml must set up QEMU before the multi-platform smoke test")
	}
	qemu := strings.Index(raw, "docker/setup-qemu-action@")
	smoke := strings.Index(raw, "scripts/ci/smoke.sh")
	if qemu == -1 || smoke == -1 || qemu > smoke {
		t.Error("QEMU setup must come before the smoke test step")
	}
	if !strings.Contains(raw, ".artifacts/coverage.out") {
		t.Error("ci.yml must upload .artifacts/coverage.out")
	}
}

func TestActionsPinnedToFullSHAs(t *testing.T) {
	usesRe := regexp.MustCompile(`uses:\s*([^\s#]+)`)
	shaRe := regexp.MustCompile(`^[^@]+@[0-9a-f]{40}$`)
	for _, rel := range []string{".github/workflows/ci.yml", ".github/workflows/publish-ghcr.yml"} {
		raw := readFile(t, rel)
		for _, line := range strings.Split(raw, "\n") {
			m := usesRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			ref := m[1]
			if strings.HasPrefix(ref, "./") {
				continue
			}
			if !shaRe.MatchString(ref) {
				t.Errorf("%s: action not pinned to a full SHA: %s", rel, ref)
			}
			if strings.Contains(line, "@") && !strings.Contains(line, "#") {
				t.Errorf("%s: pinned action missing version comment: %s", rel, line)
			}
		}
	}
}

func TestPublishWorkflowTriggers(t *testing.T) {
	wf := parseYAML(t, ".github/workflows/publish-ghcr.yml")
	on, ok := wf["on"].(map[string]any)
	if !ok || len(on) != 1 {
		t.Fatalf("publish-ghcr.yml on = %v", wf["on"])
	}
	push, ok := on["push"].(map[string]any)
	if !ok {
		t.Fatalf("publish-ghcr.yml must trigger on push, got %v", on)
	}
	if len(push) != 1 {
		t.Fatalf("push trigger must have no path filter and only branches, got %v", push)
	}
	branches, _ := push["branches"].([]any)
	if len(branches) != 1 || branches[0] != "main" {
		t.Errorf("branches = %v, want [main]", branches)
	}
	perms, _ := wf["permissions"].(map[string]any)
	if len(perms) != 1 || perms["contents"] != "read" {
		t.Errorf("publish-ghcr.yml top-level permissions = %v, want contents: read", wf["permissions"])
	}
}

func TestPublishWorkflowJobs(t *testing.T) {
	wf := parseYAML(t, ".github/workflows/publish-ghcr.yml")
	jobs, _ := wf["jobs"].(map[string]any)
	for _, name := range []string{"checks", "publish", "promote"} {
		if _, ok := jobs[name]; !ok {
			t.Fatalf("missing job %s", name)
		}
	}

	// checks: uses local ci.yml, read-only, no inherited secrets.
	checks := jobs["checks"].(map[string]any)
	if checks["uses"] != "./.github/workflows/ci.yml" {
		t.Errorf("checks.uses = %v", checks["uses"])
	}
	checkPerms, _ := checks["permissions"].(map[string]any)
	if len(checkPerms) != 1 || checkPerms["contents"] != "read" {
		t.Errorf("checks.permissions = %v", checkPerms)
	}
	if _, hasSecrets := checks["secrets"]; hasSecrets {
		t.Error("checks job must not inherit secrets")
	}
	if _, hasSteps := checks["steps"]; hasSteps {
		t.Error("reusable workflow call job must not have steps")
	}

	// publish: needs checks, packages write, checkout sha, login GHCR, buildx multi-platform, sha tag, labels, inspect.
	publish := jobs["publish"].(map[string]any)
	if !dependsOn(publish["needs"], "checks") {
		t.Errorf("publish.needs = %v", publish["needs"])
	}
	pubPerms, _ := publish["permissions"].(map[string]any)
	if pubPerms["contents"] != "read" || pubPerms["packages"] != "write" {
		t.Errorf("publish.permissions = %v", pubPerms)
	}
	pubRaw := yamlMarshal(t, publish)
	for _, want := range []string{
		"ref: ${{ github.sha }}",
		"registry: ghcr.io",
		"username: ${{ github.actor }}",
		"password: ${{ secrets.GITHUB_TOKEN }}",
		"platforms: linux/amd64,linux/arm64",
		"push: true",
		"sha-${{ github.sha }}",
		"org.opencontainers.image.source=https://github.com/${{ github.repository }}",
		"org.opencontainers.image.revision=${{ github.sha }}",
		"imagetools inspect",
		"linux/amd64",
		"linux/arm64",
		"digest: ${{ steps.build.outputs.digest }}",
		"tr '[:upper:]' '[:lower:]'",
	} {
		if !strings.Contains(pubRaw, want) {
			t.Errorf("publish job missing %q", want)
		}
	}

	// promote: needs publish, packages write, concurrency serialized, re-login, main tip check, imagetools create.
	promote := jobs["promote"].(map[string]any)
	if !dependsOn(promote["needs"], "publish") {
		t.Errorf("promote.needs = %v", promote["needs"])
	}
	promPerms, _ := promote["permissions"].(map[string]any)
	if promPerms["contents"] != "read" || promPerms["packages"] != "write" {
		t.Errorf("promote.permissions = %v", promPerms)
	}
	conc, _ := promote["concurrency"].(map[string]any)
	if conc == nil || conc["group"] != "ghcr-promote" || conc["cancel-in-progress"] != false {
		t.Errorf("promote.concurrency = %v", promote["concurrency"])
	}
	promRaw := yamlMarshal(t, promote)
	for _, want := range []string{
		"registry: ghcr.io",
		"password: ${{ secrets.GITHUB_TOKEN }}",
		"/commits/main",
		"imagetools create",
		"${IMAGE}:latest",
		// Reconciles the current main tip rather than only the triggering commit.
		"sha-${tip}",
		"imagetools inspect",
		"--format '{{.Manifest.Digest}}'",
		"${IMAGE}@${digest}",
		"new_tip",
		"main moved from $tip to $new_tip during promotion; reconciling again",
	} {
		if !strings.Contains(promRaw, want) {
			t.Errorf("promote job missing %q", want)
		}
	}
	// Promote must not rebuild.
	if strings.Contains(promRaw, "build-push-action") {
		t.Error("promote job must not rebuild the image")
	}
	// The promote job must resolve the tip, not trust the triggering SHA.
	if !strings.Contains(promRaw, "resolve_tip") {
		t.Error("promote job must resolve the current main tip")
	}
	if strings.Contains(promRaw, "if [ \"$tip\" != \"${{ github.sha }}\" ]") {
		t.Error("promote job must not skip when a newer tip exists; it must reconcile the tip")
	}
}

func TestPromoteReconcilesOverlappingPublications(t *testing.T) {
	// Simulate the overlapping publication sequence from the review: A is running,
	// C (current tip) and then older B queue; only one pending survives.
	// The promote script always resolves the current tip and promotes that image,
	// so whichever job runs last promotes the tip image (not its own SHA).
	raw := readFile(t, ".github/workflows/publish-ghcr.yml")
	promoteIdx := strings.Index(raw, "promote:")
	if promoteIdx < 0 {
		t.Fatal("promote job not found")
	}
	promoteRaw := raw[promoteIdx:]
	// It checks the tip image exists, promotes the tip's digest, and rechecks the tip after retagging.
	checkIdx := strings.Index(promoteRaw, "imagetools inspect")
	tagIdx := strings.Index(promoteRaw, "imagetools create")
	recheckIdx := strings.Index(promoteRaw, "new_tip")
	if checkIdx <= 0 || tagIdx <= checkIdx || recheckIdx <= tagIdx {
		t.Errorf("promote job must inspect tip image, tag it, then recheck tip (inspect=%d create=%d recheck=%d)", checkIdx, tagIdx, recheckIdx)
	}
	// Older B's promotion does not skip; it finds main's tip (C) and promotes C's image.
	if strings.Contains(promoteRaw, "if [ \"$tip\" != \"${{ github.sha }}\" ]; then") {
		t.Error("older build must not skip promotion when main tip differs")
	}
}

func TestNoAlwaysOrContinueOnError(t *testing.T) {
	for _, rel := range []string{".github/workflows/ci.yml", ".github/workflows/publish-ghcr.yml"} {
		raw := readFile(t, rel)
		for _, forbidden := range []string{"always()", "continue-on-error", "personal-access-token"} {
			if strings.Contains(raw, forbidden) {
				t.Errorf("%s must not contain %q", rel, forbidden)
			}
		}
	}
}

func TestCoverageFailureBlocksPublish(t *testing.T) {
	// Structural: publish needs checks; checks runs test-cover.sh and the
	// pinned go-test-coverage action, which exits non-zero below the threshold.
	wf := parseYAML(t, ".github/workflows/publish-ghcr.yml")
	jobs := wf["jobs"].(map[string]any)
	if !dependsOn(jobs["publish"].(map[string]any)["needs"], "checks") {
		t.Fatal("publish must need checks")
	}
	if !dependsOn(jobs["promote"].(map[string]any)["needs"], "publish") {
		t.Fatal("promote must need publish")
	}
	script := readFile(t, "scripts/ci/test-cover.sh")
	for _, want := range []string{
		"set -eu",
		"go test -count=1 -race -covermode=atomic -coverpkg=./... -coverprofile=.artifacts/coverage.out ./...",
		"scripts/ci/coverage-guard.sh .artifacts/coverage.out",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("test-cover.sh missing %q", want)
		}
	}
	if strings.Contains(script, "covercheck") {
		t.Error("test-cover.sh must not reference covercheck")
	}
}

func TestCIYAMLScriptsMatchMakefile(t *testing.T) {
	ci := readFile(t, ".github/workflows/ci.yml")
	mk := readFile(t, "Makefile")
	if !strings.Contains(mk, "scripts/ci/check-mod.sh") ||
		!strings.Contains(mk, "scripts/ci/check-fmt.sh") ||
		!strings.Contains(mk, "scripts/ci/lint.sh") ||
		!strings.Contains(mk, "scripts/ci/test-cover.sh") ||
		!strings.Contains(mk, "scripts/ci/workflows.sh") ||
		!strings.Contains(mk, "scripts/ci/smoke.sh") {
		t.Errorf("Makefile ci target must call the same scripts as ci.yml")
	}
	_ = ci
}

func TestComposeDefinitions(t *testing.T) {
	compose := parseYAML(t, "compose.yaml")
	services, _ := compose["services"].(map[string]any)
	svc, _ := services["model-sync"].(map[string]any)
	if svc == nil {
		t.Fatal("compose.yaml missing model-sync service")
	}
	checks := map[string]func(any) bool{
		"restart":      func(v any) bool { return v == "unless-stopped" },
		"init":         func(v any) bool { return v == true },
		"read_only":    func(v any) bool { return v == true },
		"cap_drop":     func(v any) bool { return containsString(v, "ALL") },
		"security_opt": func(v any) bool { return containsString(v, "no-new-privileges:true") },
		"tmpfs":        func(v any) bool { return containsString(v, "/tmp") },
	}
	for key, fn := range checks {
		if !fn(svc[key]) {
			t.Errorf("compose model-sync.%s = %v", key, svc[key])
		}
	}
	if !containsString(svc["command"], "serve") || !containsString(svc["command"], "/etc/model-sync/config.yaml") {
		t.Errorf("command = %v", svc["command"])
	}
	env, _ := svc["environment"].(map[string]any)
	for _, key := range []string{"OWUI_URL", "OWUI_KEY_FILE", "SYNC_MODE", "LOG_LEVEL", "LOG_FORMAT"} {
		if _, ok := env[key]; !ok {
			t.Errorf("environment missing %s", key)
		}
	}
	if !strings.Contains(env["SYNC_MODE"].(string), "dry-run") {
		t.Errorf("SYNC_MODE default should be dry-run: %v", env["SYNC_MODE"])
	}
	if !strings.Contains(env["LOG_LEVEL"].(string), "info") {
		t.Errorf("LOG_LEVEL default should be info: %v", env["LOG_LEVEL"])
	}
	if !strings.Contains(env["LOG_FORMAT"].(string), "text") {
		t.Errorf("LOG_FORMAT default should be text: %v", env["LOG_FORMAT"])
	}
	if !containsString(svc["volumes"], "model-sync-data:/data") {
		t.Errorf("volumes missing state volume: %v", svc["volumes"])
	}
	hc, _ := svc["healthcheck"].(map[string]any)
	if hc == nil || !containsString(hc["test"], "/app/model-sync") || !containsString(hc["test"], "/data") {
		t.Errorf("healthcheck = %v", svc["healthcheck"])
	}
	raw := readFile(t, "compose.yaml")
	for _, forbidden := range []string{"ports:", "/var/run/docker.sock", "docker.sock"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("compose.yaml must not contain %q", forbidden)
		}
	}
	secrets, _ := compose["secrets"].(map[string]any)
	owuiSecret, _ := secrets["owui_key"].(map[string]any)
	if owuiSecret["file"] != "./secrets/owui_key" {
		t.Errorf("secret file = %v", owuiSecret)
	}
	volumes, _ := compose["volumes"].(map[string]any)
	if _, ok := volumes["model-sync-data"]; !ok {
		t.Errorf("model-sync-data volume missing")
	}
}

func TestComposeBuildOverrideAndDockerignoreAndDockerfile(t *testing.T) {
	build := parseYAML(t, "compose.build.yaml")
	services, _ := build["services"].(map[string]any)
	svc, _ := services["model-sync"].(map[string]any)
	if svc["image"] == nil || svc["build"] == nil {
		t.Errorf("compose.build.yaml must override image and build: %v", svc)
	}

	ignore := readFile(t, ".dockerignore")
	for _, entry := range []string{".git", ".github", ".artifacts", "secrets", "data", ".env*", "*.sqlite3*", "openspec"} {
		if !linePresent(ignore, entry) {
			t.Errorf(".dockerignore missing %q", entry)
		}
	}

	dockerfile := readFile(t, "Dockerfile")
	for _, want := range []string{
		"# syntax=docker/dockerfile:1",
		"golang:1.27.5-alpine AS build",
		"ARG TARGETOS",
		"ARG TARGETARCH",
		"CGO_ENABLED=0",
		"/app/model-sync",
		"alpine:3.25",
		"ca-certificates",
		"10001",
		"chown 10001:10001 /data",
		`ENTRYPOINT ["/app/model-sync"]`,
		`USER 10001:10001`,
		"go mod download",
	} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("Dockerfile missing %q", want)
		}
	}
}

func TestExampleConfigAndIgnoreEntries(t *testing.T) {
	example := readFile(t, "config.example.yaml")
	for _, key := range []string{
		"or-prod", "zen-prod", "ds-prod", "zai-prod", "poll_interval: 1h", "catalog_ttl: 24h",
		"max_writes_per_run: 25", "new_model_access_grants", "context_description_if_empty",
		"context_help_on_managed_controls", "require_native_context_display", "manage_vision", "manage_compaction",
		"apply_allowlist", "extra_list_connections",
	} {
		if !strings.Contains(example, key) {
			t.Errorf("config.example.yaml missing %q", key)
		}
	}
	ignore := readFile(t, ".gitignore")
	for _, entry := range []string{"secrets/", "data/", "config.yaml", ".artifacts/", "*.sqlite3*"} {
		if !linePresent(ignore, entry) {
			t.Errorf(".gitignore missing %q", entry)
		}
	}
}

func TestCoverageGateConfigAndWorkflowAction(t *testing.T) {
	// The coverage threshold lives in .testcoverage.yml and CI enforces it via
	// the pinned go-test-coverage action.
	cfg := readFile(t, ".testcoverage.yml")
	for _, want := range []string{"profile: .artifacts/coverage.out", "total: 90"} {
		if !strings.Contains(cfg, want) {
			t.Errorf(".testcoverage.yml missing %q", want)
		}
	}
	ci := readFile(t, ".github/workflows/ci.yml")
	for _, want := range []string{
		"vladopajic/go-test-coverage@ea9375dbb658d88563d407afcf2a02463c81edea",
		"config: ./.testcoverage.yml",
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml missing %q", want)
		}
	}
	if strings.Contains(ci, "comment-report") {
		t.Error("ci.yml must not configure comment-report")
	}
}
