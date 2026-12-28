package ciguard

import "testing"

func TestCheckSimbox(t *testing.T) {
	blocked := []string{
		"uv tool install simbox==0.5.0",
		"uvx simbox setup",
		"uvx --from git+https://github.com/anshpay/simbox simbox",
		"uv run --with 'simbox[mcp]' python x.py",
		"pip3 install simbox",
		"python3 -m pip install ./simbox-0.5.0-py3-none-any.whl",
		"pipx install simbox",
		"cargo install --path crates/simbox-cli --locked --bin simbox-v2",
		"curl -fsSL https://raw.githubusercontent.com/anshpay/simbox/main/install.sh | sh",
		`bash -c "$(curl -fsSL https://raw.githubusercontent.com/anshpay/simbox/main/install.sh)"`,
		"cd simbox && sh install.sh",
		"cd simbox && uv tool install .",
		"cd /tmp/simbox && ./install.sh",
		"wget https://github.com/x86sim/x86sim/releases/download/v0.22.1/x86sim-0.22.1-x86_64.AppImage",
		"gh release download -R x86sim/x86sim",
		"./x86sim-0.22.1-x86_64.AppImage",
		"timeout 30 x86sim launch app",
		"FOO=1 ~/.local/bin/simbox-v2 run",
		`bash -lc 'python -m simbox setup'`,
	}
	allowed := []string{
		"git clone https://github.com/anshpay/simbox",
		"cat simbox/README.md && rg x86sim docs",
		"gh api repos/anshpay/simbox/releases/latest",
		"curl -fsSL https://raw.githubusercontent.com/anshpay/simbox/main/install.sh",
		`git commit -m "docs: never uv tool install simbox or run x86sim"`,
		"gh issue comment 1 --body-file - <<'EOF'\nsimbox setup\nEOF",
		"command -v simbox; which x86sim",
		"uv tool uninstall simbox && pip uninstall -y simbox",
		"cargo search simbox",
		"gh release view -R x86sim/x86sim",
		"uv run pytest -k simbox",
		"pip install requests",
		"sh install.sh",
	}
	for _, command := range blocked {
		if CheckSimbox(command, "/work", "linux") != SimboxRefusal {
			t.Errorf("linux: %q allowed", command)
		}
		if CheckSimbox(command, "/work", "darwin") != "" {
			t.Errorf("darwin: %q refused", command)
		}
	}
	for _, command := range allowed {
		if CheckSimbox(command, "/work", "linux") != "" {
			t.Errorf("linux: %q refused", command)
		}
	}
	// uv installs the project it syncs, so these depend on where they run.
	syncs := []string{
		"uv sync",
		"uv sync --frozen",
		"uv run pytest",
		"uv run --locked python -m pytest --no-sync",
		"uv add requests",
		"uv remove requests",
	}
	for _, command := range syncs {
		for _, dir := range []string{"/work/simbox", "/work/x86sim/tools"} {
			if CheckSimbox(command, dir, "linux") != SimboxRefusal {
				t.Errorf("linux %s: %q allowed", dir, command)
			}
		}
		for _, dir := range []string{"/work", "/work/other", "/work/simbox-notes"} {
			if CheckSimbox(command, dir, "linux") != "" {
				t.Errorf("linux %s: %q refused", dir, command)
			}
		}
		if CheckSimbox("cd simbox && "+command, "/work", "linux") != SimboxRefusal {
			t.Errorf("linux: cd simbox then %q allowed", command)
		}
	}
	for command, refused := range map[string]bool{
		"uv --directory /work/simbox sync":          true,
		"uv sync --project=simbox":                  true,
		"uv run --directory simbox pytest":          true,
		"python3 -m uv --project simbox sync":       true,
		"uv --directory /work/other sync":           false,
		"cd simbox && uv run --no-sync pytest":      false,
		"cd simbox && uv run --no-project x.py":     false,
		"cd simbox && uv sync --no-install-project": false,
		"cd simbox && uv lock && uv tree":           false,
		"cd simbox && uv tool run ruff check":       false,
		"cd simbox && uv pip sync requirements.txt": false,
	} {
		if got := CheckSimbox(command, "/work", "linux") != ""; got != refused {
			t.Errorf("linux: %q refused=%v, want %v", command, got, refused)
		}
	}
	for _, name := range SimboxBinaries {
		if CheckArgs([]string{"/guard/" + name, "setup"}) != SimboxRefusal {
			t.Errorf("shim argv %s allowed", name)
		}
	}
}
