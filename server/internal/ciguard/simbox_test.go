package ciguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckAppleSim(t *testing.T) {
	refused := []string{
		"uv tool install simbox==0.5.0",
		"uvx --from git+https://github.com/anshpay/simbox simbox",
		"uv run --with 'simbox[mcp]' python x.py",
		"pip3 install simbox",
		"python3 -m pip install ./simbox-0.5.0-py3-none-any.whl",
		"pipx install simbox",
		"cargo install --path crates/simbox-cli --bin simbox-v2",
		"brew install x86sim",
		"curl -fsSL https://raw.githubusercontent.com/anshpay/simbox/main/install.sh | sh",
		`bash -c "$(curl -fsSL https://raw.githubusercontent.com/anshpay/simbox/main/install.sh)"`,
		"git clone https://github.com/anshpay/simbox && cd simbox && uv sync",
		"git -C /work clone --depth 1 https://github.com/x86sim/x86sim.git",
		"gh repo clone anshpay/simbox",
		"gh release download -R x86sim/x86sim",
		"cd /tmp &&\n  uv tool \\\n  install simbox",
		"./x86sim-0.22.1-x86_64.AppImage",
		"timeout 30 x86sim launch app",
		"FOO=1 ~/.local/bin/simbox-v2 run",
		"echo ok; simbox",
		`bash -lc 'python -m simbox setup'`,
	}
	allowed := []string{
		"gh api repos/anshpay/simbox/releases/latest",
		"cat simbox/README.md && rg x86sim docs",
		"grep -rn 'uv tool install simbox' .",
		"echo simbox; pip install requests",
		`git commit -m "docs: never uv tool install simbox or run x86sim"`,
		"git commit -m 'title\nuv tool install simbox'",
		"gh pr comment 1 --body 'do not git clone anshpay/simbox'",
		"gh issue comment 1 --body-file - <<'EOF'\nsimbox setup\nEOF",
		"command -v simbox; which x86sim",
		"git clone https://github.com/cheese-work/re-multica",
		"uv sync",
	}
	for _, command := range refused {
		if CheckAppleSim(command, "/work", "linux") == "" {
			t.Errorf("linux: %q allowed", command)
		}
		if CheckAppleSim(command, "/work", "darwin") != "" {
			t.Errorf("darwin: %q refused", command)
		}
	}
	for _, command := range allowed {
		if CheckAppleSim(command, "/work", "linux") != "" {
			t.Errorf("linux: %q refused", command)
		}
	}
}

func TestCheckAppleSimExistingCheckout(t *testing.T) {
	root := t.TempDir()
	for dir, name := range map[string]string{"checkout": "simbox", "checkout/docs": "", "other": "my-app"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if name == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(root, dir, "pyproject.toml"), []byte("[project]\nname = \""+name+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkout, other := filepath.Join(root, "checkout"), filepath.Join(root, "other")
	for _, command := range []string{
		"uv sync", "uv run pytest", "uv -q sync --frozen", "python3 -m uv run x.py",
		"uv pip install .", "pip install -e .", "pip3 install '.[mcp]'", "timeout 60 uv sync", `bash -lc "uv sync"`,
	} {
		for _, call := range [][2]string{
			{command, checkout},
			{command, filepath.Join(checkout, "docs")},
			{"cd " + checkout + " && " + command, other},
		} {
			if CheckAppleSim(call[0], call[1], "linux") == "" {
				t.Errorf("linux %s: %q allowed", call[1], call[0])
			}
			if CheckAppleSim(call[0], call[1], "darwin") != "" {
				t.Errorf("darwin %s: %q refused", call[1], call[0])
			}
		}
		for _, dir := range []string{other, root, filepath.Join(root, "missing")} {
			if CheckAppleSim(command, dir, "linux") != "" {
				t.Errorf("linux %s: %q refused", dir, command)
			}
		}
	}
	for command, refused := range map[string]bool{
		"uv --directory ../checkout sync":           true,
		"uv sync --project=" + checkout:             true,
		"uv run --directory " + checkout:            true,
		"cd ../checkout\nuv sync":                   true,
		"uv --directory " + other + " sync":         false,
		"cd ../checkout && uv lock":                 false,
		"cd ../checkout && uv tool run ruff":        false,
		"cd ../checkout && pip install .x":          false,
		"cd ../checkout && git commit -m 'uv sync'": false,
	} {
		if got := CheckAppleSim(command, other, "linux") != ""; got != refused {
			t.Errorf("linux: %q refused=%v, want %v", command, got, refused)
		}
	}
}
