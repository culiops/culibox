package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
)

const (
	homebrewInstall = `/bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"`
	dockerEngineDoc = "https://docs.docker.com/engine/install/"
	claudeSetupDoc  = "https://docs.anthropic.com/en/docs/claude-code/setup"
)

// initDep is a program init needs on PATH.
type initDep struct {
	name string   // what the user knows it as
	bin  string   // what is looked up (a configured binary, or the default name)
	brew []string // arguments after `brew install`
	pkg  string   // distro package name; "" = no distro package, see link
	link string   // linux: where to install it from when there is no pkg
	// configured is abduco_bin as written ("" = unset), for the abduco lookup.
	configured string
}

// label is the name, with the binary when config points somewhere else.
func (p initDep) label() string {
	if p.bin != p.name {
		return fmt.Sprintf("%s (%s)", p.name, p.bin)
	}
	return p.name
}

// initClaudeBin is the claude agent's binary: by name or by binary name (as
// doctor's box-tier rows and the config writer pick it), else plain `claude`.
// Step 1 looks for it and step 6 runs `setup-token` with it.
func initClaudeBin(cfg config.Config) string {
	for _, a := range cfg.Agents {
		if a.Bin != "" && (a.Name == "claude" || filepath.Base(a.Bin) == "claude") {
			return a.Bin
		}
	}
	return "claude"
}

// initDepList is what step 1 checks, in order: abduco, docker, colima (macOS
// only: the box VM), then the default agent's binary.
func initDepList(cfg config.Config, goos string) []initDep {
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	agent := initClaudeBin(cfg)
	deps := []initDep{
		{name: "abduco", bin: or(cfg.AbducoBin, "abduco"), brew: []string{"abduco"}, pkg: "abduco", configured: cfg.AbducoBin},
		{name: "docker", bin: or(cfg.DockerBin, "docker"), brew: []string{"docker"}, link: dockerEngineDoc},
	}
	if goos == "darwin" {
		deps = append(deps, initDep{name: "colima", bin: or(cfg.ColimaBin, "colima"), brew: []string{"colima"}})
	}
	return append(deps, initDep{name: "claude", bin: agent, brew: []string{"--cask", "claude-code"}, link: claudeSetupDoc})
}

// initHave says whether p is installed. abduco uses serve's lookup (next to
// culibox counts too). Colima also gets the Homebrew prefixes,
// like boxvm.LookColima: a terminal started without them on PATH still has it.
func initHave(d initDeps, p initDep) bool {
	if p.name == "abduco" && d.resolveAbduco != nil {
		_, err := d.resolveAbduco(p.configured)
		return err == nil
	}
	if _, err := d.lookPath(p.bin); err == nil {
		return true
	}
	if p.name == "colima" && !strings.Contains(p.bin, "/") {
		for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
			if _, err := d.lookPath(filepath.Join(dir, p.bin)); err == nil {
				return true
			}
		}
	}
	return false
}

func brewLine(p initDep) string { return "brew install " + strings.Join(p.brew, " ") }

// initDepsStep is step 1: the programs init needs. macOS offers a `brew install`
// per missing one (only on a yes; Homebrew itself is never installed). Linux
// prints the install lines and never runs them. false = stopped.
func initDepsStep(u *initUI, cfg config.Config, d initDeps) bool {
	u.begin("dependencies")
	darwin := d.goos == "darwin"
	if darwin {
		if major := d.macOSMajor(); major != 0 && major < 13 {
			u.stopped(fmt.Sprintf("the box VM needs macOS 13 or newer (this is macOS %d); update macOS, then run culibox init again", major))
			return false
		}
	}
	all := initDepList(cfg, d.goos)
	var missing []initDep
	for _, p := range all {
		if !initHave(d, p) {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		// Linux: the Docker daemon is on this machine, so ask it now. macOS skips
		// this: its daemon is the box VM, which step 7 sets up and starts.
		if !darwin {
			err := d.dockerPing(cfg)
			if why, steps := initNoBoxes(cfg, d, err); why != "" {
				if !initHostOnly(u, why, steps) {
					return false
				}
				u.done()
				return true
			}
			if err != nil {
				if fix := box.DaemonFix(err); fix != "" {
					u.stopped(box.DaemonReason(err) + ". " + fix + "\nthen run culibox init again")
					return false
				}
				// Any other answer: go on. `box setup` (step 7) fails loudly if it matters.
				reason, _, _ := strings.Cut(err.Error(), "\n")
				u.say("docker found, but the Docker daemon did not answer (%s); box setup (step 7) says more", reason)
			}
		}
		if darwin {
			if ok, changed := initColimaFloor(u, cfg, d); !ok {
				return false
			} else if changed {
				u.done()
				return true
			}
		}
		names := make([]string, len(all))
		for i, p := range all {
			names[i] = p.name
		}
		u.already(strings.Join(names, ", ") + " found")
		return true
	}
	for _, p := range missing {
		u.say("missing: %s", p.label())
	}
	if !darwin {
		u.stopped(linuxInstallLines(missing, d.osRelease()) + "\nthen run culibox init again")
		return false
	}
	if !initBrewInstall(u, d, missing) {
		return false
	}
	if ok, _ := initColimaFloor(u, cfg, d); !ok {
		return false
	}
	u.done()
	return true
}

// seccompOffReason is why boxes do not start on a Docker with no seccomp profile
// (docs/STORE.md, Docker's seccomp profile).
const seccompOffReason = "Docker's seccomp profile is off, so a box could read the key of CuliBox's store"

// initNoBoxes is why the Docker that is installed cannot run boxes whatever the
// user starts or restarts, and what to do about it, one line a step. pingErr is
// what the daemon probe answered. "" when it can, or when Docker did not say: box
// setup (step 7) is loud about that.
func initNoBoxes(cfg config.Config, d initDeps, pingErr error) (why string, steps []string) {
	if errors.Is(pingErr, box.ErrDockerDesktop) {
		engine := []string{
			"Install Docker Engine in this Linux system: " + dockerEngineDoc,
			"Let your user use it: sudo usermod -aG docker \"$USER\"",
		}
		if d.getenv("WSL_DISTRO_NAME") != "" {
			steps = append(steps, "In Docker Desktop, open Settings, Resources, WSL integration, and turn it off for this distribution.")
			steps = append(steps, engine...)
			return box.ReasonDockerDesktop, append(steps, "In PowerShell, run: wsl --shutdown. Then open this distribution again.")
		}
		steps = append(steps, "Quit Docker Desktop, then run: docker context use default")
		steps = append(steps, engine...)
		return box.ReasonDockerDesktop, append(steps, "Sign out and in again.")
	}
	if pingErr != nil {
		return "", nil
	}
	if on, err := d.dockerSeccomp(cfg); err != nil || on {
		return "", nil
	}
	return seccompOffReason, []string{
		"Remove \"seccomp-profile\": \"unconfined\" from /etc/docker/daemon.json, or --seccomp-profile=unconfined from the Docker daemon's start line.",
		"Restart Docker: sudo systemctl restart docker",
	}
}

// initHostOnly says why boxes cannot start here and how to fix it, then asks
// whether to go on without them. false = stopped, to fix it first (the default).
func initHostOnly(u *initUI, why string, steps []string) bool {
	effect := "Boxes cannot start here."
	if why == seccompOffReason { // launcher.SeccompGate
		effect = "CuliBox starts no box here once it has a store, and saving your Claude token makes one."
	}
	u.say("%s. %s", why, effect)
	u.say("To fix it:")
	for i, s := range steps {
		u.say("  %d. %s", i+1, s)
	}
	u.say("Without boxes, sessions start on this machine and are not contained.")
	if !u.ask("Go on without boxes for now?", false) {
		u.stopped("do the steps above, then run culibox init again")
		return false
	}
	u.noBoxes = why
	return true
}

// initColimaFloor checks colima against boxvm.MinColima (#368) and offers
// `brew upgrade colima` the way step 1 offers installs: only on a yes, and a
// no, a failed upgrade or one that still leaves colima too old stops init with
// the line to run. A version that cannot be read is said and init goes on
// (box setup checks it again). changed is true when it upgraded colima. It
// stops instead when there is no brew to upgrade with.
func initColimaFloor(u *initUI, cfg config.Config, d initDeps) (ok, changed bool) {
	if d.colimaVersion == nil {
		return true, false
	}
	v := d.colimaVersion(cfg)
	good, known := boxvm.ColimaFloor(v)
	switch {
	case !known:
		u.say("cannot read colima's version (%q); CuliBox needs colima %s or newer", v, boxvm.MinColima)
		return true, false
	case good:
		return true, false
	}
	const upgrade = "brew upgrade colima"
	why := fmt.Sprintf("colima %s is older than %s, which CuliBox needs (older colima adds its cache folder to the box VM, so every boxed spawn is refused)", v, boxvm.MinColima)
	if _, err := d.lookPath("brew"); err != nil {
		u.stopped(why + "; upgrade colima, then run culibox init again")
		return false, false
	}
	if !u.ask(why+". Upgrade it with `"+upgrade+"`?", false) {
		u.stopped("run `" + upgrade + "`, then culibox init again")
		return false, false
	}
	if err := d.run("brew", "upgrade", "colima"); err != nil {
		u.stopped(fmt.Sprintf("`%s` failed: %v; fix that, then run culibox init again", upgrade, err))
		return false, false
	}
	nv := d.colimaVersion(cfg)
	if g, k := boxvm.ColimaFloor(nv); k && !g {
		u.stopped(fmt.Sprintf("colima is still %s after `%s`; CuliBox needs %s or newer. Upgrade it, then run culibox init again", nv, upgrade, boxvm.MinColima))
		return false, false
	}
	u.say("upgraded: colima")
	return true, true
}

// initColimaVersion is `colima version` for init's step 1, run with the
// pinned environment of the VM config the data root would give (never the
// user's ~/.colima); "" when colima or docker cannot be found.
func initColimaVersion(cfg config.Config, home string) string {
	colima, err := boxvm.LookColima(cfg.ColimaBin)
	if err != nil {
		return ""
	}
	docker, err := box.LookDocker(cfg.DockerBin)
	if err != nil {
		return ""
	}
	dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home))
	if err != nil {
		return ""
	}
	cpus, mem := boxvm.HostSize()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return boxvm.ColimaVersion(ctx, boxvm.ConfigFor(cfg, dataDir, home, colima, docker, cpus, mem))
}

// initBrewInstall asks, per missing program in order, whether to brew install
// it. Anything declined, failed or still not found after the install stops
// init with the brew lines for what is left. The caller ends the step.
func initBrewInstall(u *initUI, d initDeps, missing []initDep) bool {
	if _, err := d.lookPath("brew"); err != nil {
		var b strings.Builder
		b.WriteString("Homebrew is not installed. Install it from https://brew.sh :\n")
		b.WriteString(homebrewInstall + "\n")
		b.WriteString("then run culibox init again; it will offer to install:")
		for _, p := range missing {
			b.WriteString("\n" + brewLine(p))
		}
		u.stopped(b.String())
		return false
	}
	var still, installed []initDep
	for i, p := range missing {
		if !u.ask(fmt.Sprintf("Install %s with `%s`?", p.name, brewLine(p)), false) {
			still = append(still, p)
			continue
		}
		args := append([]string{"install"}, p.brew...)
		if err := d.run("brew", args...); err != nil {
			u.say("`%s` failed: %v", brewLine(p), err)
			still = append(still, missing[i:]...)
			break
		}
		if !initHave(d, p) {
			u.say("%s is installed but still not found on PATH (looked for %s)", p.name, p.bin)
			still = append(still, p)
			continue
		}
		installed = append(installed, p)
	}
	for _, p := range installed {
		u.say("installed: %s", p.name)
	}
	if len(still) > 0 {
		var b strings.Builder
		b.WriteString("still missing; run:")
		for _, p := range still {
			b.WriteString("\n" + brewLine(p))
		}
		b.WriteString("\nthen run culibox init again")
		u.stopped(b.String())
		return false
	}
	return true
}

// linuxInstallLines is how to install each missing program on this distro. It
// is only ever printed.
func linuxInstallLines(missing []initDep, distro string) string {
	var lines []string
	for _, p := range missing {
		switch {
		case p.pkg == "":
			lines = append(lines, fmt.Sprintf("%s: install it, see %s", p.name, p.link))
		case distro == "debian" || distro == "ubuntu":
			lines = append(lines, "sudo apt install "+p.pkg)
		case distro == "fedora":
			lines = append(lines, "sudo dnf install "+p.pkg)
		case distro == "arch":
			lines = append(lines, "sudo pacman -S "+p.pkg)
		default:
			lines = append(lines, fmt.Sprintf("install %s with your package manager", p.pkg))
		}
	}
	return strings.Join(lines, "\n")
}
