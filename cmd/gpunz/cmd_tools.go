package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

func cmdVersion(a *app, args []string) error {
	if _, err := parseArgs(a.flagSet("version"), args); err != nil {
		return err
	}
	if a.g.json {
		return a.writeRaw([]byte(fmt.Sprintf(`{"version":%q,"os":%q,"arch":%q}`, version, runtime.GOOS, runtime.GOARCH)))
	}
	fmt.Fprintf(a.stdout, "gpunz %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
	return nil
}

// binaryName is the release asset for this platform, e.g. gpunz-linux-amd64.
func binaryName(goos, goarch string) string {
	name := "gpunz-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// Release files contain a stable major.minor.patch with no tag prefix.
func parseRelease(s string) ([3]uint64, bool) {
	var numbers [3]uint64
	parts := strings.Split(s, ".")
	if len(parts) != len(numbers) {
		return numbers, false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil || (len(part) > 1 && part[0] == '0') {
			return numbers, false
		}
		numbers[i] = n
	}
	return numbers, true
}

// go install at a release tag embeds the module version without setting -X main.version.
func installedVersion(build, module string) string {
	if tag, found := strings.CutPrefix(module, "v"); build == "dev" && found {
		if _, ok := parseRelease(tag); ok {
			return tag
		}
	}
	return build
}

type releaseInfo struct {
	version string
	numbers [3]uint64
	digest  [sha256.Size]byte
}

func fetchRelease(a *app) (releaseInfo, error) {
	raw, err := fetchText(a.hc, a.updateBase+"VERSION", 64)
	if err != nil {
		return releaseInfo{}, err
	}
	digest := sha256.Sum256([]byte(raw))
	if line, ok := strings.CutSuffix(raw, "\n"); ok {
		raw = strings.TrimSuffix(line, "\r")
	}
	numbers, ok := parseRelease(raw)
	if !ok {
		return releaseInfo{}, fmt.Errorf("%s", a.tr("invalid release VERSION", "некорректный номер выпуска в VERSION"))
	}
	return releaseInfo{version: raw, numbers: numbers, digest: digest}, nil
}

func cmdUpdate(a *app, args []string) error {
	fs := a.flagSet("update")
	force := fs.Bool("force", false, "reinstall even when already up to date")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	exe, err := a.exePath()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	release, err := fetchRelease(a)
	if err != nil {
		return err
	}
	latest := release.version
	if version != "dev" {
		current, ok := parseRelease(strings.TrimPrefix(version, "v"))
		if !ok {
			return fmt.Errorf("%s", a.tr("cannot determine the installed release", "не удалось определить установленную версию"))
		}
		switch slices.Compare(release.numbers[:], current[:]) {
		case -1:
			return fmt.Errorf(a.tr("refusing to downgrade gpunz from %s to %s", "отменено понижение версии gpunz с %s до %s"), version, latest)
		case 0:
			if !*force {
				removeOldBinary(exe)
				fmt.Fprintf(a.stdout, a.tr("gpunz %s is already the latest version.\n", "gpunz %s уже последней версии.\n"), version)
				return nil
			}
		}
	}
	fmt.Fprintf(a.stdout, a.tr("Downloading gpunz %s...\n", "Загружаем gpunz %s...\n"), latest)
	tmp, err := downloadVerified(a.hc, a.updateBase, runtime.GOOS, runtime.GOARCH, filepath.Dir(exe), release.digest)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	// The latest directory can switch to another release during the download.
	confirmed, err := fetchRelease(a)
	if err != nil {
		return err
	}
	if confirmed != release {
		return fmt.Errorf("%s", a.tr("release changed during download. Run gpunz update again.", "версия изменилась во время загрузки. Повторите gpunz update."))
	}
	if err := replaceExecutable(exe, tmp); err != nil {
		return fmt.Errorf("%s: %v", a.tr("cannot replace the binary; try again with administrator rights", "не удалось заменить файл; повторите с правами администратора"), err)
	}
	fmt.Fprintf(a.stdout, a.tr("Updated gpunz %s -> %s (%s)\n", "gpunz обновлён: %s -> %s (%s)\n"), version, latest, exe)
	return nil
}

func fetchText(hc *http.Client, u string, limit int64) (string, error) {
	resp, err := hc.Get(u)
	if err != nil {
		return "", fmt.Errorf("cannot download %s: %v", u, unwrapURLErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(b)) > limit {
		return "", fmt.Errorf("release metadata exceeds %d bytes", limit)
	}
	return string(b), err
}

// expectedSum finds the SHA-256 for name in a sha256sum-style listing.
func expectedSum(sums, name string) (string, bool) {
	sc := bufio.NewScanner(strings.NewReader(sums))
	var sum string
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 || len(f[0]) != sha256.Size*2 {
			return "", false
		}
		if _, err := hex.DecodeString(f[0]); err != nil {
			return "", false
		}
		if strings.TrimPrefix(f[1], "*") == name {
			if sum != "" {
				return "", false
			}
			sum = strings.ToLower(f[0])
		}
	}
	return sum, sum != "" && sc.Err() == nil
}

// downloadVerified fetches the binary for goos/goarch into dir and checks its SHA-256
// against SHA256SUMS. It returns the temp file path; the file is never installed unverified.
func downloadVerified(hc *http.Client, base, goos, goarch, dir string, versionDigest [sha256.Size]byte) (string, error) {
	name := binaryName(goos, goarch)
	sums, err := fetchText(hc, base+"SHA256SUMS", 1<<20)
	if err != nil {
		return "", err
	}
	// A stale checksum list and its old binary can agree with each other even when VERSION is new.
	if sum, ok := expectedSum(sums, "VERSION"); !ok || sum != hex.EncodeToString(versionDigest[:]) {
		return "", fmt.Errorf("SHA256SUMS does not match VERSION")
	}
	want, ok := expectedSum(sums, name)
	if !ok {
		return "", fmt.Errorf("missing, invalid or duplicate SHA256SUMS entry for %s", name)
	}
	resp, err := hc.Get(base + name)
	if err != nil {
		return "", fmt.Errorf("cannot download %s: %v", name, unwrapURLErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", name, resp.StatusCode)
	}
	tmp, err := os.CreateTemp(dir, "gpunz-update-*")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil && n == 0 {
		err = fmt.Errorf("empty download for %s", name)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("checksum mismatch for %s: expected %s, got %s", name, want, got)
	}
	if goos != "windows" {
		if err := os.Chmod(tmp.Name(), 0o755); err != nil {
			os.Remove(tmp.Name())
			return "", err
		}
	}
	return tmp.Name(), nil
}

// replaceExecutable swaps exe for the verified tmp file. Windows cannot overwrite a
// running binary, but it can rename one, so the old file is moved aside first.
func replaceExecutable(exe, tmp string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(tmp, exe)
	}
	old := exe + ".old"
	os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(tmp, exe); err != nil {
		os.Rename(old, exe)
		return err
	}
	// the running binary is locked and stays as .old until the next run (removeOldBinary); a copy that is not running
	// goes now
	os.Remove(old)
	return nil
}

// removeOldBinary deletes the leftover from a previous Windows update, if it is unlocked.
func removeOldBinary(exe string) {
	os.Remove(exe + ".old")
}

var completionCommands = []string{"login", "logout", "whoami", "balance", "topup", "gpus", "search", "templates",
	"ssh-keys", "create", "instances", "ls", "show", "start", "stop", "destroy", "ssh", "logs", "api-keys",
	"version", "update", "completion"}

var completionFlags = map[string][]string{
	"login":     {"--key", "--no-browser"},
	"topup":     {"--currency", "--no-browser", "--no-qr"},
	"search":    {"--gpu", "--num-gpus", "--type", "--max-price", "--country", "--min-reliability", "--verified", "--min-vram", "--min-cuda", "--min-disk", "--min-down", "--order", "--limit"},
	"create":    {"--template", "--disk", "--name", "--type", "--ssh-key", "--env", "--onstart"},
	"instances": {"--all"},
	"ls":        {"--all"},
	"destroy":   {"-y"},
	"logs":      {"--tail"},
	"api-keys":  {"ls", "create", "rm"},
	"ssh-keys":  {"ls", "add", "rm"},
	"update":    {"--force"},
}

var globalFlags = []string{"--json", "--api-url", "--api-key"}

func cmdCompletion(a *app, args []string) error {
	if len(args) != 1 {
		return usageErr("%s", a.tr("usage: gpunz completion bash|zsh|fish|powershell", "использование: gpunz completion bash|zsh|fish|powershell"))
	}
	cmds := strings.Join(completionCommands, " ")
	var flagLines strings.Builder
	for _, c := range completionCommands {
		if f, ok := completionFlags[c]; ok {
			fmt.Fprintf(&flagLines, "    %s) COMPREPLY=( $(compgen -W %q -- \"$cur\") ); return ;;\n", c, strings.Join(append(f, globalFlags...), " "))
		}
	}
	switch args[0] {
	case "bash", "zsh":
		prefix := ""
		if args[0] == "zsh" {
			prefix = "autoload -U +X bashcompinit && bashcompinit\n"
		}
		fmt.Fprintf(a.stdout, `%s_gpunz() {
  local cur="${COMP_WORDS[COMP_CWORD]}" cmd="${COMP_WORDS[1]}"
  if [ "$COMP_CWORD" -eq 1 ]; then
    COMPREPLY=( $(compgen -W %q -- "$cur") ); return
  fi
  case "$cmd" in
%s    *) COMPREPLY=( $(compgen -W %q -- "$cur") ) ;;
  esac
}
complete -F _gpunz gpunz
`, prefix, cmds, flagLines.String(), strings.Join(globalFlags, " "))
	case "fish":
		fmt.Fprintf(a.stdout, "complete -c gpunz -f -n __fish_use_subcommand -a %q\n", cmds)
		for _, c := range completionCommands {
			for _, f := range completionFlags[c] {
				if strings.HasPrefix(f, "--") {
					fmt.Fprintf(a.stdout, "complete -c gpunz -f -n '__fish_seen_subcommand_from %s' -l %s\n", c, strings.TrimPrefix(f, "--"))
				}
			}
		}
		fmt.Fprintln(a.stdout, "complete -c gpunz -f -l json\ncomplete -c gpunz -f -l api-url\ncomplete -c gpunz -f -l api-key")
	case "powershell":
		quoted := make([]string, len(completionCommands))
		for i, c := range completionCommands {
			quoted[i] = "'" + c + "'"
		}
		fmt.Fprintf(a.stdout, `Register-ArgumentCompleter -Native -CommandName gpunz -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $cmds = @(%s)
    $cmds | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
        [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
    }
}
`, strings.Join(quoted, ", "))
	default:
		return usageErr("%s: %s", a.tr("unknown shell", "неизвестная оболочка"), args[0])
	}
	return nil
}
