package extract

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/ArisCorporation/sc-goetl/internal/config"
	"github.com/ArisCorporation/sc-goetl/internal/utils"
)

// Result captures the outcome of the extract phase.
type Result struct {
	RawDir        string
	NormalizedDir string
	Discovered    []string
}

var (
	requiredFiles = []string{"manufacturers.json", "ships.json", "items.json"}
	optionalFiles = []string{
		"ship_variants.json",
		"hardpoints.json",
		"item_stats.json",
		"ship_stats.json",
		"installed_items.json",
	}
)

// Run executes the extract phase of the ETL, invoking external tooling as configured.
func Run(ctx context.Context, cfg *config.Config) (*Result, error) {
	rawDir := filepath.Join(cfg.DataRoot, "raw", cfg.Channel, cfg.Version)
	normalizedDir := filepath.Join(cfg.DataRoot, "normalized", cfg.Channel, cfg.Version)

	rawDirHasData, err := utils.DirectoryHasPayload(rawDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	shouldRunUnp4k := cfg.Unp4kEnable &&
		cfg.P4KPath != "" &&
		cfg.Unp4k.Bin != "" &&
		(cfg.ForceUnp4k || !rawDirHasData)

	if shouldRunUnp4k {
		if err := os.RemoveAll(rawDir); err != nil {
			return nil, fmt.Errorf("remove raw directory: %w", err)
		}
		if err := utils.EnsureDir(rawDir); err != nil {
			return nil, fmt.Errorf("ensure raw directory: %w", err)
		}

		argSets := [][]string{}
		if len(cfg.Unp4k.Args) > 0 {
			argSets = append(argSets, cfg.Unp4k.Args)
		} else {
			argSets = append(argSets,
				[]string{"{{p4k}}", "*.xml"},
				[]string{"{{p4k}}", "*.ini"},
			)
		}
		for _, args := range argSets {
			if err := runUnp4k(ctx, runUnp4kConfig{
				Bin:       cfg.Unp4k.Bin,
				Args:      args,
				P4KPath:   cfg.P4KPath,
				OutputDir: rawDir,
				WineBin:   cfg.WineBin,
			}); err != nil {
				return nil, err
			}
		}
	}

	if cfg.UnforgeEnable && cfg.Unforge.Bin != "" {
		if err := runUnforge(ctx, runUnforgeConfig{
			Bin:       cfg.Unforge.Bin,
			Args:      cfg.Unforge.Args,
			TargetDir: rawDir,
			WineBin:   cfg.WineBin,
		}); err != nil {
			return nil, err
		}
	}

	if cfg.ScdEnable && cfg.ScDataDump.Bin != "" {
		if err := runScDataDumper(ctx, runScDataDumperConfig{
			Bin:       cfg.ScDataDump.Bin,
			Args:      cfg.ScDataDump.Args,
			InputDir:  rawDir,
			OutputDir: coalesce(cfg.ScDataDump.OutputDir, rawDir),
			WineBin:   cfg.WineBin,
		}); err != nil {
			return nil, err
		}
		if err := validateScDataDumperOutputs(rawDir); err != nil {
			return nil, err
		}
	}

	exists, err := utils.PathExists(rawDir)
	if err != nil {
		return nil, err
	}
	if !exists {
		if cfg.P4KPath != "" {
			return nil, fmt.Errorf("raw data directory missing after extraction. expected files under %s", rawDir)
		}
		return nil, fmt.Errorf("raw data directory missing: %s", rawDir)
	}

	if err := validateRequiredFiles(rawDir); err != nil {
		return nil, err
	}

	discovered, err := discoverJSON(rawDir)
	if err != nil {
		return nil, err
	}

	if err := utils.EnsureDir(normalizedDir); err != nil {
		return nil, err
	}

	utils.Logger().Info("Extraction check complete",
		"raw_dir", rawDir,
		"normalized_dir", normalizedDir,
		"files", len(discovered),
	)

	return &Result{
		RawDir:        rawDir,
		NormalizedDir: normalizedDir,
		Discovered:    discovered,
	}, nil
}

type runUnp4kConfig struct {
	Bin       string
	Args      []string
	P4KPath   string
	OutputDir string
	WineBin   string
}

func runUnp4k(ctx context.Context, cfg runUnp4kConfig) error {
	bin := toAbs(cfg.Bin)
	templateArgs := cfg.Args
	if len(templateArgs) == 0 {
		templateArgs = []string{"{{p4k}}", "*.xml"}
	}

	absP4k := cfg.P4KPath
	if !filepath.IsAbs(absP4k) {
		if wd, err := os.Getwd(); err == nil {
			absP4k = filepath.Join(wd, absP4k)
		}
	}

	resolved := []string{}
	hasP4k := false
	for _, arg := range templateArgs {
		switch arg {
		case "{{p4k}}":
			resolved = append(resolved, absP4k)
			hasP4k = true
		case "{{output}}":
			resolved = append(resolved, cfg.OutputDir)
		default:
			value := strings.ReplaceAll(arg, "{{p4k}}", absP4k)
			value = strings.ReplaceAll(value, "{{output}}", cfg.OutputDir)
			if strings.Contains(value, absP4k) {
				hasP4k = true
			}
			resolved = append(resolved, value)
		}
	}
	if !hasP4k {
		resolved = append([]string{absP4k}, resolved...)
	}

	if err := utils.EnsureDir(cfg.OutputDir); err != nil {
		return err
	}

	utils.Logger().Info("Running unp4k", "bin", bin, "args", resolved, "p4k", absP4k, "output", cfg.OutputDir)
	return utils.RunExternal(ctx, bin, resolved, utils.RunOptions{
		WorkingDir: cfg.OutputDir,
		WineBin:    cfg.WineBin,
	})
}

type runUnforgeConfig struct {
	Bin       string
	Args      []string
	TargetDir string
	WineBin   string
}

func runUnforge(ctx context.Context, cfg runUnforgeConfig) error {
	bin := toAbs(cfg.Bin)
	if resolvedBin, err := resolveUnforgeBin(bin); err != nil {
		return err
	} else if resolvedBin != bin {
		utils.Logger().Warn("Configured unforge binary missing; using detected CLI binary instead",
			"requested_bin", bin,
			"fallback_bin", resolvedBin,
		)
		bin = resolvedBin
	}
	templateArgs := cfg.Args
	if len(templateArgs) == 0 {
		templateArgs = []string{"{{input}}"}
	}

	absTarget := cfg.TargetDir
	if !filepath.IsAbs(absTarget) {
		if wd, err := os.Getwd(); err == nil {
			absTarget = filepath.Join(wd, absTarget)
		}
	}

	resolved := []string{}
	hasInput := false
	for _, arg := range templateArgs {
		switch arg {
		case "{{input}}":
			resolved = append(resolved, absTarget)
			hasInput = true
		default:
			value := strings.ReplaceAll(arg, "{{input}}", absTarget)
			if strings.Contains(value, absTarget) {
				hasInput = true
			}
			resolved = append(resolved, value)
		}
	}
	if !hasInput {
		return errors.New("unforge arguments must include the {{input}} placeholder")
	}

	utils.Logger().Info("Running unforge", "bin", bin, "args", resolved, "target", absTarget)
	return utils.RunExternal(ctx, bin, resolved, utils.RunOptions{
		WorkingDir: absTarget,
		WineBin:    cfg.WineBin,
	})
}

func resolveUnforgeBin(bin string) (string, error) {
	exists, err := utils.PathExists(bin)
	if err != nil {
		return "", err
	}
	if exists {
		return bin, nil
	}

	if strings.EqualFold(filepath.Base(bin), "unforge.exe") {
		candidate := filepath.Join(filepath.Dir(bin), "unforge.cli.exe")
		exists, err := utils.PathExists(candidate)
		if err != nil {
			return "", err
		}
		if exists {
			return candidate, nil
		}
	}

	return "", fmt.Errorf("unforge binary not found: %s", bin)
}

type runScDataDumperConfig struct {
	Bin       string
	Args      []string
	InputDir  string
	OutputDir string
	WineBin   string
}

func runScDataDumper(ctx context.Context, cfg runScDataDumperConfig) error {
	if len(cfg.Args) == 0 {
		utils.Logger().Warn("scdatadumper configured without arguments – skipping converter step.")
		return nil
	}

	bin := toAbs(cfg.Bin)
	absInput := toAbs(cfg.InputDir)
	absOutput := toAbs(cfg.OutputDir)
	hostBaseDir := toAbs("bins/scdatadumper")

	resolvedBin, err := resolveScDataDumperBin(ctx, bin, hostBaseDir)
	if err != nil {
		return err
	}
	bin = resolvedBin

	argPlaceholders := make([]string, len(cfg.Args))
	resolved := make([]string, len(cfg.Args))
	for i, arg := range cfg.Args {
		switch arg {
		case "{{input}}":
			resolved[i] = absInput
			argPlaceholders[i] = "input"
		case "{{output}}":
			resolved[i] = absOutput
			argPlaceholders[i] = "output"
		default:
			value := strings.ReplaceAll(arg, "{{input}}", absInput)
			value = strings.ReplaceAll(value, "{{output}}", absOutput)
			resolved[i] = value
		}
	}

	normalizedBin := strings.ToLower(filepath.Base(bin))
	hostImportDir := filepath.Join(hostBaseDir, "import")
	hostExportDir := filepath.Join(hostBaseDir, "export")
	cliEntrypoint := filepath.Join(hostBaseDir, "cli.php")
	needsIconvDirective, err := phpNeedsExtensionDirective(ctx, bin, "iconv")
	if err != nil {
		return err
	}

	if err := repairScDataDumperVolumeOwnership(ctx, hostBaseDir); err != nil {
		utils.Logger().Warn("Failed to normalize scdatadumper volume ownership before cleanup", "error", err)
	}

	if err := os.RemoveAll(hostImportDir); err != nil {
		return err
	}
	if err := utils.CopyDir(absInput, hostImportDir); err != nil {
		return err
	}
	if err := os.Chmod(hostImportDir, 0o777); err != nil {
		return err
	}

	if err := os.RemoveAll(hostExportDir); err != nil {
		return err
	}
	if err := utils.EnsureDir(hostExportDir); err != nil {
		return err
	}
	if err := os.Chmod(hostExportDir, 0o777); err != nil {
		return err
	}

	containerInput := "/var/www/html/import"
	containerOutput := "/var/www/html/export"
	isComposeWrapper := normalizedBin == "docker-compose" || normalizedBin == "podman-compose"
	isComposeCLI := normalizedBin == "docker" || normalizedBin == "podman"

	if isComposeCLI || isComposeWrapper {
		for i, placeholder := range argPlaceholders {
			if placeholder == "" {
				continue
			}
			switch placeholder {
			case "input":
				resolved[i] = containerInput
			case "output":
				resolved[i] = containerOutput
			}
		}
		for i, value := range resolved {
			value = strings.ReplaceAll(value, absInput, containerInput)
			value = strings.ReplaceAll(value, absOutput, containerOutput)
			resolved[i] = value
		}
	}

	utils.Logger().Info("Running scdatadumper", "bin", bin, "args", resolved, "input", cfg.InputDir, "output", cfg.OutputDir)

	if isComposeCLI || isComposeWrapper {
		upArgs := []string{"up", "-d", "--force-recreate"}
		baseArgs := []string{}
		if isComposeCLI {
			baseArgs = append([]string{"compose", "--project-directory", hostBaseDir, "-f", filepath.Join(hostBaseDir, "compose.yaml")}, upArgs...)
		} else {
			baseArgs = append([]string{"--project-directory", hostBaseDir, "-f", filepath.Join(hostBaseDir, "compose.yaml")}, upArgs...)
		}
		if err := utils.RunExternal(ctx, bin, baseArgs, utils.RunOptions{WineBin: cfg.WineBin}); err != nil {
			return err
		}
		execPrefix := []string{}
		if isComposeCLI {
			execPrefix = []string{"compose", "--project-directory", hostBaseDir, "-f", filepath.Join(hostBaseDir, "compose.yaml"), "exec", "scdatadumper"}
		} else {
			execPrefix = []string{"--project-directory", hostBaseDir, "-f", filepath.Join(hostBaseDir, "compose.yaml"), "exec", "scdatadumper"}
		}
		generateArgs := append(execPrefix, "php", "cli.php", "generate:cache", containerInput)
		if err := utils.RunExternal(ctx, bin, generateArgs, utils.RunOptions{WineBin: cfg.WineBin}); err != nil {
			return err
		}
		runArgs := append([]string(nil), resolved...)
		if len(runArgs) == 0 || strings.ToLower(filepath.Base(runArgs[0])) != "php" {
			runArgs = append([]string{"php"}, runArgs...)
		}
		runArgs = append(execPrefix, runArgs...)
		if err := utils.RunExternal(ctx, bin, runArgs, utils.RunOptions{WineBin: cfg.WineBin}); err != nil {
			return err
		}
		if err := repairScDataDumperVolumeOwnership(ctx, hostBaseDir); err != nil {
			utils.Logger().Warn("Failed to normalize scdatadumper volume ownership after container run", "error", err)
		}
	} else {
		if normalizedBin == "php" || strings.HasSuffix(normalizedBin, ".php") {
			resolveArgs := func(args []string) []string {
				out := make([]string, len(args))
				for i, arg := range args {
					switch arg {
					case "cli.php":
						out[i] = cliEntrypoint
					case cfg.InputDir, absInput:
						out[i] = absInput
					case cfg.OutputDir, absOutput:
						out[i] = absOutput
					default:
						value := strings.ReplaceAll(arg, cfg.InputDir, absInput)
						value = strings.ReplaceAll(value, cfg.OutputDir, absOutput)
						out[i] = value
					}
				}
				if needsIconvDirective {
					out = prependPHPExtensionDirective(out, "iconv")
				}
				return out
			}
			if err := utils.RunExternal(ctx, bin, resolveArgs([]string{"cli.php", "generate:cache", absInput}), utils.RunOptions{
				WineBin:    cfg.WineBin,
				WorkingDir: hostBaseDir,
			}); err != nil {
				return err
			}
			if err := utils.RunExternal(ctx, bin, resolveArgs(resolved), utils.RunOptions{
				WineBin:    cfg.WineBin,
				WorkingDir: hostBaseDir,
			}); err != nil {
				return err
			}
		} else {
			if err := utils.RunExternal(ctx, bin, resolved, utils.RunOptions{WineBin: cfg.WineBin}); err != nil {
				return err
			}
		}
	}

	if exists, err := utils.PathExists(hostExportDir); err == nil && exists {
		if err := utils.EnsureDir(absOutput); err != nil {
			return err
		}
		if err := utils.CopyDir(hostExportDir, absOutput); err != nil {
			return err
		}
	}
	if exists, err := utils.PathExists(hostImportDir); err == nil && exists {
		if err := mirrorScDataDumperCacheFiles(hostImportDir, absInput); err != nil {
			return err
		}
	}
	return nil
}

func mirrorScDataDumperCacheFiles(hostImportDir, rawDir string) error {
	entries, err := os.ReadDir(hostImportDir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if entry.IsDir() || !isScDataDumperCacheFile(entry.Name()) {
			continue
		}
		src := filepath.Join(hostImportDir, entry.Name())
		dest := filepath.Join(rawDir, entry.Name())
		if err := copyFile(src, dest); err != nil {
			return err
		}
	}

	return nil
}

func isScDataDumperCacheFile(name string) bool {
	switch {
	case strings.HasPrefix(name, "classTo") && strings.HasSuffix(name, ".json"):
		return true
	case strings.HasPrefix(name, "uuidTo") && strings.HasSuffix(name, ".json"):
		return true
	case strings.HasPrefix(name, "entityMetadataMap-") && strings.HasSuffix(name, ".json"):
		return true
	case strings.HasPrefix(name, "tagdatabase-") && strings.HasSuffix(name, ".json"):
		return true
	case name == "socpak_mappings.json":
		return true
	default:
		return false
	}
}

func validateScDataDumperOutputs(rawDir string) error {
	allEmpty, err := scDataDumperCoreOutputsEmpty(rawDir)
	if err != nil || !allEmpty {
		return err
	}

	cacheEmpty, err := scDataDumperCacheEmpty(rawDir)
	if err != nil {
		return err
	}
	if !cacheEmpty {
		return fmt.Errorf("scdatadumper produced empty core exports in %s despite non-empty cache files; inspect items.json, ships.json and manufacturers.json", rawDir)
	}

	return fmt.Errorf("scdatadumper produced empty core exports and empty cache files in %s; detected %s", rawDir, scDataFormatHint(rawDir))
}

func scDataDumperCoreOutputsEmpty(rawDir string) (bool, error) {
	coreFiles := []string{"items.json", "ships.json", "manufacturers.json"}
	allEmpty := true

	for _, name := range coreFiles {
		path := filepath.Join(rawDir, name)
		exists, err := utils.PathExists(path)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, nil
		}

		count, err := jsonTopLevelCount(path)
		if err != nil {
			return false, fmt.Errorf("read scdatadumper output %s: %w", path, err)
		}
		if count > 0 {
			allEmpty = false
		}
	}

	return allEmpty, nil
}

func scDataDumperCacheEmpty(rawDir string) (bool, error) {
	platform := scDataDumperCachePlatform()
	cacheFiles := []string{
		fmt.Sprintf("classToPathMap-%s.json", platform),
		fmt.Sprintf("entityMetadataMap-%s.json", platform),
		fmt.Sprintf("uuidToPathMap-%s.json", platform),
	}

	for _, name := range cacheFiles {
		path := filepath.Join(rawDir, name)
		exists, err := utils.PathExists(path)
		if err != nil {
			return false, err
		}
		if !exists {
			continue
		}

		count, err := jsonTopLevelCount(path)
		if err != nil {
			return false, fmt.Errorf("read scdatadumper cache %s: %w", path, err)
		}
		if count > 0 {
			return false, nil
		}
	}

	return true, nil
}

func jsonTopLevelCount(path string) (int, error) {
	var payload any
	if err := utils.ReadJSON(path, &payload); err != nil {
		return 0, err
	}

	switch v := payload.(type) {
	case []any:
		return len(v), nil
	case map[string]any:
		return len(v), nil
	default:
		return 0, nil
	}
}

func scDataFormatHint(rawDir string) string {
	game2XML, _ := utils.PathExists(filepath.Join(rawDir, "Data", "Game2.xml"))
	game2DCB, _ := utils.PathExists(filepath.Join(rawDir, "Data", "Game2.dcb"))

	switch {
	case !game2XML && game2DCB:
		return "the newer raw XML/DCB layout (`Data/Game2.dcb` present, `Data/Game2.xml` missing) that this bundled scdatadumper does not yet parse into Foundry cache records"
	default:
		return "an unsupported raw XML format for this bundled scdatadumper"
	}
}

func scDataDumperCachePlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "Darwin"
	default:
		return "Linux"
	}
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := utils.EnsureDir(filepath.Dir(dest)); err != nil {
		return err
	}

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := out.ReadFrom(in); err != nil {
		return err
	}

	return out.Chmod(0o664)
}

func resolveScDataDumperBin(ctx context.Context, bin, hostBaseDir string) (string, error) {
	normalizedBin := strings.ToLower(filepath.Base(bin))
	isLocalPHP := normalizedBin == "php" || strings.HasSuffix(normalizedBin, ".php")
	if !isLocalPHP {
		return bin, nil
	}

	if err := ensureLocalScDataDumperRuntime(ctx, bin, hostBaseDir); err != nil {
		return "", err
	}

	return bin, nil
}

func ensureLocalScDataDumperRuntime(ctx context.Context, bin, hostBaseDir string) error {
	autoload := filepath.Join(hostBaseDir, "vendor", "autoload.php")
	exists, err := utils.PathExists(autoload)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("missing scdatadumper dependencies: %s not found; run `composer install --no-dev` in %s or use `--scd-bin docker`", autoload, hostBaseDir)
	}

	available, err := phpModuleAvailable(ctx, bin, "iconv")
	if err != nil {
		return fmt.Errorf("probe PHP modules for scdatadumper: %w", err)
	}
	if !available {
		loadable, err := phpModuleLoadable(ctx, bin, "iconv")
		if err != nil {
			return fmt.Errorf("probe PHP extension `iconv` for scdatadumper: %w", err)
		}
		if !loadable {
			return fmt.Errorf("PHP extension `iconv` is missing for %s; enable it or use `--scd-bin docker`", bin)
		}
	}

	return nil
}

func detectComposeBin(ctx context.Context) string {
	candidates := []struct {
		bin  string
		args []string
	}{
		{bin: "docker", args: []string{"compose", "version"}},
		{bin: "docker-compose", args: []string{"version"}},
		{bin: "podman", args: []string{"compose", "version"}},
		{bin: "podman-compose", args: []string{"version"}},
	}

	for _, candidate := range candidates {
		cmd := exec.CommandContext(ctx, candidate.bin, candidate.args...)
		if err := cmd.Run(); err == nil {
			return candidate.bin
		}
	}

	return ""
}

func repairScDataDumperVolumeOwnership(ctx context.Context, hostBaseDir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}

	composeBin := detectComposeBin(ctx)
	if composeBin == "" {
		return nil
	}

	uid := os.Getuid()
	gid := os.Getgid()
	if uid <= 0 || gid <= 0 {
		return nil
	}

	script := fmt.Sprintf(
		"chown -R %d:%d /var/www/html/import /var/www/html/export >/dev/null 2>&1 || true; chmod -R u+rwX,g+rwX,o+rX /var/www/html/import /var/www/html/export >/dev/null 2>&1 || true",
		uid,
		gid,
	)
	args := composeExecArgs(composeBin, hostBaseDir, "exec", "-u", "0", "scdatadumper", "sh", "-lc", script)
	cmd := exec.CommandContext(ctx, composeBin, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			message = err.Error()
		}
		if strings.Contains(message, "service \"scdatadumper\" is not running") ||
			strings.Contains(message, "No container found") ||
			strings.Contains(message, "no such service") {
			return nil
		}
		return fmt.Errorf("%s", message)
	}

	return nil
}

func composeExecArgs(bin, hostBaseDir string, args ...string) []string {
	prefix := []string{"--project-directory", hostBaseDir, "-f", filepath.Join(hostBaseDir, "compose.yaml")}
	switch strings.ToLower(filepath.Base(bin)) {
	case "docker", "podman":
		prefix = append([]string{"compose"}, prefix...)
	}
	return append(prefix, args...)
}

func phpModuleAvailable(ctx context.Context, bin, module string) (bool, error) {
	cmd := exec.CommandContext(ctx, bin, "-m")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("%s -m failed: %w", bin, err)
	}

	for _, line := range strings.Split(string(output), "\n") {
		if strings.EqualFold(strings.TrimSpace(line), module) {
			return true, nil
		}
	}

	return false, nil
}

func phpModuleLoadable(ctx context.Context, bin, module string) (bool, error) {
	cmd := exec.CommandContext(ctx, bin, "-d", "extension="+module, "-m")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("%s -d extension=%s -m failed: %w", bin, module, err)
	}

	for _, line := range strings.Split(string(output), "\n") {
		if strings.EqualFold(strings.TrimSpace(line), module) {
			return true, nil
		}
	}

	return false, nil
}

func phpNeedsExtensionDirective(ctx context.Context, bin, module string) (bool, error) {
	available, err := phpModuleAvailable(ctx, bin, module)
	if err != nil {
		return false, err
	}
	if available {
		return false, nil
	}

	loadable, err := phpModuleLoadable(ctx, bin, module)
	if err != nil {
		return false, err
	}

	return loadable, nil
}

func prependPHPExtensionDirective(args []string, module string) []string {
	directive := "extension=" + module

	for i := 0; i < len(args)-1; i++ {
		if args[i] != "-d" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(args[i+1]), directive) {
			return args
		}
	}

	out := make([]string, 0, len(args)+2)
	out = append(out, "-d", directive)
	out = append(out, args...)
	return out
}

func coalesce(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func toAbs(path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return path
	}
	if strings.ContainsAny(path, "/\\") {
		if wd, err := os.Getwd(); err == nil {
			return filepath.Join(wd, path)
		}
		return filepath.Clean(path)
	}
	return path
}

func validateRequiredFiles(rawDir string) error {
	for _, file := range requiredFiles {
		exists, err := utils.PathExists(filepath.Join(rawDir, file))
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("missing required raw data file: %s", file)
		}
	}
	var missing []string
	for _, file := range optionalFiles {
		exists, err := utils.PathExists(filepath.Join(rawDir, file))
		if err != nil {
			return err
		}
		if !exists {
			missing = append(missing, file)
		}
	}
	if len(missing) > 0 {
		utils.Logger().Warn("Optional raw files missing (will be skipped)", "files", missing)
	}
	return nil
}

func discoverJSON(root string) ([]string, error) {
	discovered := []string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".json") {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			discovered = append(discovered, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(discovered)
	return discovered, nil
}

func init() {
	// Windows path normalisation ensures consistent logging.
	if runtime.GOOS == "windows" {
		for i, file := range requiredFiles {
			requiredFiles[i] = filepath.ToSlash(file)
		}
		for i, file := range optionalFiles {
			optionalFiles[i] = filepath.ToSlash(file)
		}
	}
}
