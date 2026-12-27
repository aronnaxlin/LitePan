package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"litepan/internal/buildinfo"
	"litepan/internal/offlinedownload"
)

type cliInvocation struct {
	Req         Request
	Host        string
	JSON        bool
	Quiet       bool
	Wait        bool
	Timeout     int
	OfflineWait []string
	UploadAdd   *uploadAddOpts
	ConfirmYes  bool

	// Phase 3 & 4 client-side / hybrid fields
	PlanOutFile        string
	ValidatePlanFile   string
	ApplyPlanFile      string
	ApplyVerify        bool
	ApplyKeepGoing     bool
	ApplyPublish       bool
	ApplyDetach        bool
	ApplyTitle         string
	ExplainOffline     *explainParams
	LoginOpts          *loginOpts
	LogoutOnly         bool
	SkillAction        string // list | install | status
	SkillTarget        string
	SkillStub          bool
	SkillForce         bool
	SkillRoots         []string
	ConfigSetHost      *string
	ConfigClearHost    bool
	ConfigSetAccount   *int64
	ConfigServerMut    bool
	TMDBTokenFlag      string
	GatewayImportFiles *gatewayImportFiles
}

type gatewayImportFiles struct {
	QueueFile string
	JobsFile  string
	UsersFile string
}

func parse(args []string) (Request, string, error) {
	inv, err := parseCLI(args)
	if err != nil {
		return Request{}, "", err
	}
	return inv.Req, inv.Host, nil
}

// flagScanner parses GNU-style flags anywhere in the arg list (stopping at "--").
type flagScanner struct {
	boolFlags  map[string]bool
	valFlags   map[string][]string
	positional []string
}

func isFlagToken(a string) bool {
	if len(a) <= 1 || a[0] != '-' {
		return false
	}
	// Treat negative numbers like -2 as values rather than flags.
	if a[1] >= '0' && a[1] <= '9' {
		return false
	}
	return true
}

func scanFlags(args []string, valued map[string]bool) (*flagScanner, error) {
	fs := &flagScanner{
		boolFlags: map[string]bool{},
		valFlags:  map[string][]string{},
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			fs.positional = append(fs.positional, args[i+1:]...)
			break
		}
		if !isFlagToken(a) {
			fs.positional = append(fs.positional, a)
			continue
		}
		if k, v, ok := strings.Cut(a, "="); ok {
			if !valued[k] {
				return nil, fmt.Errorf("未知选项或不支持赋值：%s", k)
			}
			if v == "" {
				return nil, fmt.Errorf("选项 %s 不能为空", k)
			}
			fs.valFlags[k] = append(fs.valFlags[k], v)
			continue
		}
		if valued[a] {
			i++
			if i >= len(args) || args[i] == "" || isFlagToken(args[i]) {
				return nil, fmt.Errorf("选项 %s 缺少参数值", a)
			}
			fs.valFlags[a] = append(fs.valFlags[a], args[i])
			continue
		}
		fs.boolFlags[a] = true
	}
	return fs, nil
}

func (f *flagScanner) last(keys ...string) string {
	for _, k := range keys {
		if vs := f.valFlags[k]; len(vs) > 0 {
			return vs[len(vs)-1]
		}
	}
	return ""
}

func (f *flagScanner) all(keys ...string) []string {
	var out []string
	for _, k := range keys {
		out = append(out, f.valFlags[k]...)
	}
	return out
}

func (f *flagScanner) has(keys ...string) bool {
	for _, k := range keys {
		if f.boolFlags[k] {
			return true
		}
	}
	return false
}

func (f *flagScanner) checkAllowed(allowedBools, allowedVals map[string]bool) error {
	for k := range f.boolFlags {
		if !allowedBools[k] {
			return fmt.Errorf("当前命令不支持选项：%s", k)
		}
	}
	for k := range f.valFlags {
		if !allowedVals[k] {
			return fmt.Errorf("当前命令不支持选项：%s", k)
		}
	}
	return nil
}

var allValuedFlags = map[string]bool{
	"--account": true, "--host": true,
	"--to": true, "--cid": true, "--password": true, "-p": true,
	"--id": true, "--depth": true, "-d": true, "--under": true, "--as": true,
	"--limit": true, "-n": true, "--offset": true,
	"--mode": true, "--timeout": true, "--set-base-url": true,
	"--task": true, "--write-mode": true, "--status": true, "--keyword": true, "-k": true,
	"--media-type": true, "--tmdb": true, "--type": true, "-t": true, "--title": true, "--year": true,
	"--library": true, "-l": true, "--config-id": true,
	"--strm-task": true, "--cache-config": true, "--emby-library": true,
	"--dest": true, "--provider": true,
	"--name": true, "--on-conflict": true, "--include": true, "--exclude": true, "--interval": true, "--retry": true,
	// Phase 3 & 4 valued flags
	"--lang": true, "--language": true, "--season": true, "-s": true, "--ext": true, "--token": true,
	"--severity": true, "--ignore": true, "--min-size-mb": true,
	"--out": true, "-o": true,
	"--category": true, "-c": true, "--page": true, "--sort-by": true, "--unset": true,
	"--kind": true, "--target": true, "--categories": true, "--description": true,
	"--source": true, "--scope-pages": true, "--filter": true, "--group-by": true, "--format": true,
	"--rss": true, "--subgroup": true, "--episode-offset": true, "--proxy": true, "--hash": true, "--ep": true, "--episode": true,
	"--username": true, "-u": true, "--code": true,
	"--root":     true,
	"--set-host": true, "--set-account": true, "--set-fetcher": true, "--set-verify-attempts": true,
	"--set-pipeline-cache": true, "--set-pipeline-strm": true, "--set-pipeline-emby": true,
	"--add-ignore": true, "--remove-ignore": true,
	"--note": true, "--queue": true, "--jobs": true, "--users": true,
}

func parseCLI(args []string) (*cliInvocation, error) {
	// Note: "explain TARGET --name" uses --name as a boolean flag, whereas "upload add --name N" uses --name as a valued flag.
	valued := allValuedFlags
	if len(args) > 0 && args[0] == "explain" {
		valued = make(map[string]bool, len(allValuedFlags))
		for k, v := range allValuedFlags {
			if k != "--name" {
				valued[k] = v
			}
		}
	}

	fs, err := scanFlags(args, valued)
	if err != nil {
		return nil, err
	}

	rc := loadRemoteConfig()
	inv := &cliInvocation{
		Host:  firstNonEmpty(os.Getenv("LITEPAN_HOST"), rc.Host),
		JSON:  fs.has("--json"),
		Quiet: fs.has("--quiet", "-q"),
	}
	if h := fs.last("--host"); h != "" {
		if h == "local" {
			inv.Host = ""
		} else {
			inv.Host = h
		}
	}
	accStr := os.Getenv("LITEPAN_ACCOUNT_ID")
	if accStr == "" && rc.AccountID > 0 {
		accStr = strconv.FormatInt(rc.AccountID, 10)
	}
	if accStr == "" {
		accStr = "1"
	}
	if a := fs.last("--account"); a != "" {
		accStr = a
	}
	accID, err := strconv.ParseInt(accStr, 10, 64)
	if err != nil || accID < 1 {
		return nil, errors.New("--account 必须是正整数")
	}
	inv.Req.Account = accID

	words := fs.positional
	if len(words) == 0 {
		return nil, errors.New("参数不正确，请查看 litepan --help")
	}

	gBools := map[string]bool{"--json": true, "--quiet": true, "-q": true}
	gVals := map[string]bool{"--account": true, "--host": true}
	allow := func(bools []string, vals []string) error {
		ab := map[string]bool{}
		av := map[string]bool{}
		for k := range gBools {
			ab[k] = true
		}
		for k := range gVals {
			av[k] = true
		}
		for _, k := range bools {
			ab[k] = true
		}
		for _, k := range vals {
			av[k] = true
		}
		return fs.checkAllowed(ab, av)
	}
	parseIntOpt := func(raw string, def int) (int, error) {
		if raw == "" {
			return def, nil
		}
		v, err := strconv.Atoi(raw)
		if err != nil {
			return 0, fmt.Errorf("无效整数参数：%s", raw)
		}
		return v, nil
	}
	parseOptIntPtr := func(raw string) (*int, error) {
		if raw == "" {
			return nil, nil
		}
		v, err := strconv.Atoi(raw)
		if err != nil {
			return nil, fmt.Errorf("无效整数参数：%s", raw)
		}
		return &v, nil
	}
	parseInt64Arg := func(raw, label string) (int64, error) {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			return 0, fmt.Errorf("%s 必须是正整数", label)
		}
		return v, nil
	}

	cmd := words[0]
	rest := words[1:]

	switch cmd {
	case "status":
		if err := allow(nil, nil); err != nil || len(rest) != 0 {
			return nil, errors.New("status 不接受额外参数")
		}
		inv.Req.Command = "status"

	case "login":
		if err := allow(nil, []string{"--username", "-u", "--password", "-p", "--code"}); err != nil || len(rest) != 0 {
			return nil, errors.New("用法：litepan login --host https://... [-u USER] [-p PASS] [--code CODE]")
		}
		inv.Req.Command = "login"
		inv.LoginOpts = &loginOpts{
			Host:     inv.Host,
			Username: fs.last("--username", "-u"),
			Password: fs.last("--password", "-p"),
			Code:     fs.last("--code"),
			Account:  inv.Req.Account,
		}

	case "logout":
		if err := allow(nil, nil); err != nil || len(rest) != 0 {
			return nil, errors.New("logout 不接受额外参数")
		}
		inv.Req.Command = "logout"
		inv.LogoutOnly = true

	case "config":
		if err := allow(
			[]string{"--clear-host"},
			[]string{
				"--set-host", "--set-account", "--set-fetcher", "--set-verify-attempts",
				"--set-pipeline-cache", "--set-pipeline-strm", "--set-pipeline-emby",
				"--add-ignore", "--remove-ignore",
			},
		); err != nil || len(rest) != 0 {
			return nil, errors.New("用法：litepan config [--set-host URL] [--clear-host] [--set-account ID] [--set-fetcher URL] [--add-ignore PAT] [--remove-ignore PAT]")
		}
		inv.Req.Command = "config"
		if h := fs.last("--set-host"); h != "" {
			if h == "local" {
				inv.ConfigClearHost = true
			} else {
				inv.ConfigSetHost = &h
			}
		}
		if fs.has("--clear-host") {
			inv.ConfigClearHost = true
		}
		if a := fs.last("--set-account"); a != "" {
			id, err := parseInt64Arg(a, "--set-account")
			if err != nil {
				return nil, err
			}
			inv.ConfigSetAccount = &id
		}
		var cp cliConfigParams
		if v := fs.last("--set-fetcher"); v != "" {
			cp.FetcherBase = &v
			inv.ConfigServerMut = true
		}
		if v := fs.last("--set-verify-attempts"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, errors.New("--set-verify-attempts 必须是非负整数")
			}
			cp.VerifyAttempts = &n
			inv.ConfigServerMut = true
		}
		if v := fs.last("--set-pipeline-cache"); v != "" {
			id, err := parseInt64Arg(v, "--set-pipeline-cache")
			if err != nil {
				return nil, err
			}
			cp.PipelineCacheConfig = &id
			inv.ConfigServerMut = true
		}
		if v := fs.last("--set-pipeline-strm"); v != "" {
			id, err := parseInt64Arg(v, "--set-pipeline-strm")
			if err != nil {
				return nil, err
			}
			cp.PipelineStrmTask = &id
			inv.ConfigServerMut = true
		}
		if v := fs.last("--set-pipeline-emby"); v != "" {
			cp.PipelineEmbyLibrary = &v
			inv.ConfigServerMut = true
		}
		if add := fs.all("--add-ignore"); len(add) > 0 {
			cp.AddIgnore = add
			inv.ConfigServerMut = true
		}
		if rm := fs.all("--remove-ignore"); len(rm) > 0 {
			cp.RemoveIgnore = rm
			inv.ConfigServerMut = true
		}
		inv.Req.Params = mustMarshal(cp)

	case "skill":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan skill list|install|status")
		}
		sub, subRest := rest[0], rest[1:]
		inv.Req.Command = "skill " + sub
		inv.SkillAction = sub
		switch sub {
		case "list":
			if err := allow(nil, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan skill list")
			}
		case "install":
			if err := allow([]string{"--stub", "--force"}, nil); err != nil || len(subRest) > 1 {
				return nil, errors.New("用法：litepan skill install [TARGET_DIR] [--stub] [--force]")
			}
			if len(subRest) == 1 {
				inv.SkillTarget = subRest[0]
			}
			inv.SkillStub = fs.has("--stub")
			inv.SkillForce = fs.has("--force")
		case "status":
			if err := allow(nil, []string{"--root"}); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan skill status [--root DIR]...")
			}
			inv.SkillRoots = fs.all("--root")
		default:
			return nil, errors.New("未知 skill 子命令，支持 list / install / status")
		}

	case "scan":
		if err := allow([]string{"--untagged-only", "--summary", "--refresh"}, []string{"--depth", "-d", "--ignore"}); err != nil || len(rest) != 1 {
			return nil, errors.New("用法：litepan scan LIBRARY [--depth N] [--untagged-only] [--summary] [--ignore PAT] [--refresh]")
		}
		depth, err := parseIntOpt(fs.last("--depth", "-d"), 3)
		if err != nil || depth < 1 {
			return nil, errors.New("--depth 必须是正整数")
		}
		inv.Req.Command = "scan"
		inv.Req.Refresh = fs.has("--refresh")
		inv.Req.Params = mustMarshal(scanParams{
			Library:      rest[0],
			Depth:        depth,
			UntaggedOnly: fs.has("--untagged-only"),
			Summary:      fs.has("--summary"),
			Ignore:       fs.all("--ignore"),
		})

	case "doctor":
		if err := allow([]string{"--verify-tmdb", "--refresh"}, []string{"--severity", "-s", "--ignore"}); err != nil {
			return nil, err
		}
		sev := fs.last("--severity", "-s")
		if sev != "" && sev != "error" && sev != "warn" && sev != "info" {
			return nil, errors.New("--severity 只能是 error、warn 或 info")
		}
		inv.Req.Command = "doctor"
		inv.Req.Refresh = fs.has("--refresh")
		inv.Req.Params = mustMarshal(doctorParams{
			Libraries:  rest,
			Severity:   sev,
			Ignore:     fs.all("--ignore"),
			VerifyTMDB: fs.has("--verify-tmdb"),
		})

	case "intake":
		if err := allow([]string{"--show-skipped", "--no-descend", "--refresh"}, []string{"--min-size-mb"}); err != nil || len(rest) != 1 {
			return nil, errors.New("用法：litepan intake STAGING [--show-skipped] [--min-size-mb N] [--no-descend] [--refresh]")
		}
		minMB, err := parseIntOpt(fs.last("--min-size-mb"), 0)
		if err != nil || minMB < 0 {
			return nil, errors.New("--min-size-mb 必须是非负整数")
		}
		descend := !fs.has("--no-descend")
		inv.Req.Command = "intake"
		inv.Req.Refresh = fs.has("--refresh")
		inv.Req.Params = mustMarshal(intakeParams{
			Staging:     rest[0],
			ShowSkipped: fs.has("--show-skipped"),
			MinSizeMB:   minMB,
			Descend:     &descend,
		})

	case "explain":
		if err := allow([]string{"--name"}, nil); err != nil || len(rest) != 1 {
			return nil, errors.New("用法：litepan explain TARGET [--name]")
		}
		ep := explainParams{Target: rest[0], AsName: fs.has("--name")}
		inv.Req.Command = "explain"
		inv.Req.Params = mustMarshal(ep)
		if ep.AsName {
			inv.ExplainOffline = &ep
		}

	case "tmdb":
		if err := parseTMDB(fs, rest, inv, allow, parseIntOpt, parseOptIntPtr); err != nil {
			return nil, err
		}

	case "source":
		if err := parseSource(fs, rest, inv, allow, parseIntOpt); err != nil {
			return nil, err
		}

	case "anime":
		if err := parseAnime(fs, rest, inv, allow, parseIntOpt); err != nil {
			return nil, err
		}

	case "sub":
		if err := parseSub(fs, rest, inv, allow, parseIntOpt, parseOptIntPtr); err != nil {
			return nil, err
		}

	case "gateway":
		if err := parseGateway(fs, rest, inv, allow, parseIntOpt); err != nil {
			return nil, err
		}

	case "portal":
		if err := parsePortal(fs, rest, inv, allow); err != nil {
			return nil, err
		}

	case "ls":
		if err := allow([]string{"--refresh", "--dirs", "--parse"}, []string{"--id"}); err != nil || len(rest) > 1 {
			return nil, errors.New("用法：litepan ls [PATH] [--id ID] [--refresh] [--dirs] [--parse]")
		}
		inv.Req.Command = "ls"
		inv.Req.Refresh = fs.has("--refresh")
		p := lsParams{FileID: fs.last("--id"), DirsOnly: fs.has("--dirs"), Parse: fs.has("--parse")}
		if len(rest) == 1 {
			p.Path = rest[0]
			inv.Req.Text = rest[0]
		} else {
			inv.Req.Text = "/"
		}
		inv.Req.Params = mustMarshal(p)

	case "tree":
		if err := allow([]string{"--refresh"}, []string{"--depth", "-d"}); err != nil || len(rest) > 1 {
			return nil, errors.New("用法：litepan tree [PATH] [--depth N] [--refresh]")
		}
		depth, err := parseIntOpt(fs.last("--depth", "-d"), 2)
		if err != nil || depth < 1 {
			return nil, errors.New("--depth 必须是正整数")
		}
		p := treeParams{Path: "/", Depth: depth}
		if len(rest) == 1 {
			p.Path = rest[0]
		}
		inv.Req.Command = "tree"
		inv.Req.Refresh = fs.has("--refresh")
		inv.Req.Params = mustMarshal(p)

	case "find":
		if err := allow([]string{"--dirs", "--refresh"}, []string{"--under", "--depth", "-d"}); err != nil || len(rest) != 1 {
			return nil, errors.New("用法：litepan find KEYWORD [--under PATH] [--depth N] [--dirs]")
		}
		depth, err := parseIntOpt(fs.last("--depth", "-d"), 3)
		if err != nil || depth < 1 {
			return nil, errors.New("--depth 必须是正整数")
		}
		inv.Req.Command = "find"
		inv.Req.Refresh = fs.has("--refresh")
		inv.Req.Params = mustMarshal(findParams{Keyword: rest[0], Under: fs.last("--under"), Depth: depth, DirsOnly: fs.has("--dirs")})

	case "mkdir":
		if err := allow([]string{"--commit"}, nil); err != nil || len(rest) != 1 {
			return nil, errors.New("用法：litepan mkdir PATH [--commit]")
		}
		inv.Req.Command = "mkdir"
		inv.Req.Commit = fs.has("--commit")
		inv.Req.Params = mustMarshal(mkdirParams{Path: rest[0]})

	case "mv":
		if err := allow([]string{"--commit", "--create", "--no-create"}, []string{"--id", "--as"}); err != nil {
			return nil, err
		}
		fid := fs.last("--id")
		var src, dst string
		switch {
		case fid != "" && len(rest) == 1:
			dst = rest[0]
		case len(rest) == 2:
			src, dst = rest[0], rest[1]
		default:
			return nil, errors.New("用法：litepan mv SOURCE DEST [--id ID] [--as NAME] [--no-create] [--commit]")
		}
		create := !fs.has("--no-create")
		inv.Req.Command = "mv"
		inv.Req.Commit = fs.has("--commit")
		inv.Req.Params = mustMarshal(mvParams{Source: src, Dest: dst, FileID: fid, RenameTo: fs.last("--as"), Create: &create})

	case "rename":
		if err := allow([]string{"--commit"}, []string{"--id"}); err != nil {
			return nil, err
		}
		fid := fs.last("--id")
		var src, newName string
		switch {
		case fid != "" && len(rest) == 1:
			newName = rest[0]
		case len(rest) == 2:
			src, newName = rest[0], rest[1]
		default:
			return nil, errors.New("用法：litepan rename PATH NEW_NAME [--id ID] [--commit]")
		}
		inv.Req.Command = "rename"
		inv.Req.Commit = fs.has("--commit")
		inv.Req.Params = mustMarshal(renameParams{Path: src, NewName: newName, FileID: fid})

	case "rm":
		if err := allow([]string{"--commit"}, nil); err != nil || len(rest) == 0 {
			return nil, errors.New("用法：litepan rm PATH... [--commit]")
		}
		inv.Req.Command = "rm"
		inv.Req.Commit = fs.has("--commit")
		inv.Req.Params = mustMarshal(rmParams{Paths: rest})

	case "organize":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan organize plan|validate|apply|history|journal|undo")
		}
		switch rest[0] {
		case "plan":
			if err := allow([]string{"--only-untagged", "--refresh"}, []string{"--out", "-o", "--library", "--depth", "-d", "--ignore"}); err != nil || len(rest) != 2 {
				return nil, errors.New("用法：litepan organize plan SOURCE [-o FILE] [--library PATH] [--depth N] [--only-untagged]")
			}
			depth, err := parseIntOpt(fs.last("--depth", "-d"), 3)
			if err != nil || depth < 1 {
				return nil, errors.New("--depth 必须是正整数")
			}
			inv.Req.Command = "organize plan"
			inv.Req.Refresh = fs.has("--refresh")
			inv.PlanOutFile = fs.last("--out", "-o")
			inv.Req.Params = mustMarshal(organizePlanParams{
				Source:       rest[1],
				Library:      fs.last("--library"),
				Depth:        depth,
				OnlyUntagged: fs.has("--only-untagged"),
				Ignore:       fs.all("--ignore"),
			})
		case "validate":
			if err := allow(nil, nil); err != nil || len(rest) != 2 {
				return nil, errors.New("用法：litepan organize validate FILE")
			}
			inv.Req.Command = "organize validate"
			inv.ValidatePlanFile = rest[1]
		case "apply":
			if err := allow([]string{"--commit", "--no-verify", "--keep-going", "--publish", "--detach"}, []string{"--title", "--timeout"}); err != nil || len(rest) != 2 {
				return nil, errors.New("用法：litepan organize apply FILE [--commit] [--no-verify] [--keep-going] [--publish] [--detach]")
			}
			to, err := parseIntOpt(fs.last("--timeout"), 900)
			if err != nil {
				return nil, err
			}
			inv.Req.Command = "organize apply"
			inv.Req.Commit = fs.has("--commit")
			inv.ApplyPlanFile = rest[1]
			inv.ApplyVerify = !fs.has("--no-verify")
			inv.ApplyKeepGoing = fs.has("--keep-going")
			inv.ApplyPublish = fs.has("--publish")
			inv.ApplyDetach = fs.has("--detach")
			inv.ApplyTitle = fs.last("--title")
			inv.Timeout = to
		case "history", "journal":
			if err := allow(nil, []string{"--limit", "-n"}); err != nil || len(rest) != 1 {
				return nil, errors.New("用法：litepan organize history [--limit N]")
			}
			lim, err := parseIntOpt(fs.last("--limit", "-n"), 20)
			if err != nil {
				return nil, err
			}
			inv.Req.Command = "organize history"
			inv.Req.Params = mustMarshal(historyParams{Limit: lim})
		case "undo":
			if err := allow([]string{"--commit"}, nil); err != nil || len(rest) > 2 {
				return nil, errors.New("用法：litepan organize undo [JOURNAL_ID] [--commit]")
			}
			jid := ""
			if len(rest) == 2 {
				jid = rest[1]
			}
			inv.Req.Command = "organize undo"
			inv.Req.Commit = fs.has("--commit")
			inv.Req.Params = mustMarshal(undoParams{JournalID: jid})
		default:
			return nil, errors.New("未知 organize 子命令，支持 plan / validate / apply / history / journal / undo")
		}

	case "share":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan share ls|save|login|logout")
		}
		sub := rest[0]
		subRest := rest[1:]
		inv.Req.Command = "share " + sub
		switch sub {
		case "ls":
			if err := allow(nil, []string{"--password", "-p", "--cid"}); err != nil || len(subRest) != 1 {
				return nil, errors.New("用法：litepan share ls TEXT|- [--password CODE] [--cid ID]")
			}
			inv.Req.Text = subRest[0]
			inv.Req.Password = fs.last("--password", "-p")
			inv.Req.CID = fs.last("--cid")
		case "save":
			if err := allow([]string{"--commit"}, []string{"--password", "-p", "--to"}); err != nil || len(subRest) != 1 || fs.last("--to") == "" {
				return nil, errors.New("用法：litepan share save TEXT|- --to /目录 [--password CODE] [--commit]")
			}
			inv.Req.Text = subRest[0]
			inv.Req.Password = fs.last("--password", "-p")
			inv.Req.To = fs.last("--to")
			inv.Req.Commit = fs.has("--commit")
		case "login", "logout":
			if err := allow(nil, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("share login/logout 不接受位置参数")
			}
		default:
			return nil, errors.New("未知 share 子命令")
		}

	case "cache":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan cache list|refresh|stop|stats|clear")
		}
		sub, subRest := rest[0], rest[1:]
		inv.Req.Command = "cache " + sub
		switch sub {
		case "list", "stats":
			if err := allow(nil, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("参数不正确")
			}
		case "refresh", "stop":
			if err := allow(nil, nil); err != nil || len(subRest) != 1 {
				return nil, fmt.Errorf("用法：litepan cache %s CONFIG_ID", sub)
			}
			id, err := parseInt64Arg(subRest[0], "缓存任务 ID")
			if err != nil {
				return nil, err
			}
			inv.Req.Params = mustMarshal(cacheIDParams{ConfigID: id})
		case "clear":
			if err := allow([]string{"--yes", "-y"}, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan cache clear [--yes]")
			}
			inv.ConfirmYes = fs.has("--yes", "-y")
		default:
			return nil, errors.New("未知 cache 子命令")
		}

	case "strm":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan strm list|run|stop|toggle|settings|dir-status|generate-here|scrape")
		}
		sub, subRest := rest[0], rest[1:]
		if sub == "scrape" {
			if err := parseStrmScrape(fs, subRest, inv, allow, parseIntOpt, parseInt64Arg); err != nil {
				return nil, err
			}
			break
		}
		inv.Req.Command = "strm " + sub
		switch sub {
		case "list":
			if err := allow(nil, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("参数不正确")
			}
		case "run":
			if err := allow([]string{"--wait"}, []string{"--mode", "--timeout"}); err != nil || len(subRest) != 1 {
				return nil, errors.New("用法：litepan strm run TASK_ID [--mode auto|full|branch] [--wait] [--timeout 600]")
			}
			id, err := parseInt64Arg(subRest[0], "STRM 任务 ID")
			if err != nil {
				return nil, err
			}
			to, err := parseIntOpt(fs.last("--timeout"), 600)
			if err != nil {
				return nil, err
			}
			inv.Wait = fs.has("--wait")
			inv.Timeout = to
			inv.Req.Params = mustMarshal(strmTaskParams{TaskID: id, Mode: fs.last("--mode")})
		case "stop", "toggle":
			if err := allow(nil, nil); err != nil || len(subRest) != 1 {
				return nil, fmt.Errorf("用法：litepan strm %s TASK_ID", sub)
			}
			id, err := parseInt64Arg(subRest[0], "STRM 任务 ID")
			if err != nil {
				return nil, err
			}
			inv.Req.Params = mustMarshal(strmTaskParams{TaskID: id})
		case "settings":
			if err := allow(nil, []string{"--set-base-url"}); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan strm settings [--set-base-url URL]")
			}
			inv.Req.Params = mustMarshal(strmSettingsParams{BaseURL: fs.last("--set-base-url")})
		case "dir-status", "generate-here":
			if err := allow(nil, nil); err != nil || len(subRest) != 1 {
				return nil, fmt.Errorf("用法：litepan strm %s PATH", sub)
			}
			inv.Req.Params = mustMarshal(strmDirParams{Path: subRest[0]})
		default:
			return nil, errors.New("未知 strm 子命令")
		}

	case "emby":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan emby libraries|refresh|test|config")
		}
		sub, subRest := rest[0], rest[1:]
		inv.Req.Command = "emby " + sub
		switch sub {
		case "libraries":
			if err := allow(nil, []string{"--config-id"}); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan emby libraries [--config-id ID]")
			}
			inv.Req.Params = mustMarshal(embyConfigParams{ConfigID: fs.last("--config-id")})
		case "refresh":
			if err := allow(nil, []string{"--library", "-l", "--mode", "--config-id"}); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan emby refresh [--library ID] [--mode MODE] [--config-id ID]")
			}
			inv.Req.Params = mustMarshal(embyRefreshParams{
				LibraryID: fs.last("--library", "-l"),
				Mode:      fs.last("--mode"),
				ConfigID:  fs.last("--config-id"),
			})
		case "test", "config":
			if err := allow(nil, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("参数不正确")
			}
		default:
			return nil, errors.New("未知 emby 子命令")
		}

	case "task":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan task list|health|bindings|job|jobs|pipeline|publish")
		}
		sub, subRest := rest[0], rest[1:]
		inv.Req.Command = "task " + sub
		switch sub {
		case "list", "health":
			if err := allow(nil, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("参数不正确")
			}
		case "bindings":
			if err := allow(nil, []string{"--config-id"}); err != nil {
				return nil, err
			}
			bp := bindingParams{Action: "list", ConfigID: fs.last("--config-id")}
			if len(subRest) > 0 {
				bp.Action = subRest[0]
				switch bp.Action {
				case "list":
					if len(subRest) != 1 {
						return nil, errors.New("用法：litepan task bindings list")
					}
				case "set":
					if len(subRest) != 3 {
						return nil, errors.New("用法：litepan task bindings set PATH LIBRARY_ID [--config-id ID]")
					}
					bp.Path, bp.LibraryID = subRest[1], subRest[2]
				case "rm":
					if len(subRest) != 2 {
						return nil, errors.New("用法：litepan task bindings rm PATH")
					}
					bp.Path = subRest[1]
				default:
					return nil, errors.New("用法：litepan task bindings [list|set|rm]")
				}
			}
			inv.Req.Params = mustMarshal(bp)
		case "job", "jobs":
			if err := allow(nil, []string{"--limit", "-n"}); err != nil || len(subRest) > 1 {
				return nil, errors.New("用法：litepan task job [JOB_ID] | task jobs [--limit N]")
			}
			lim, err := parseIntOpt(fs.last("--limit", "-n"), 20)
			if err != nil {
				return nil, err
			}
			jp := jobQueryParams{Limit: lim}
			if len(subRest) == 1 {
				jp.JobID = subRest[0]
			}
			inv.Req.Params = mustMarshal(jp)
		case "pipeline":
			if err := allow([]string{"--skip-scrape", "--skip-emby"}, []string{"--strm-task", "--cache-config", "--emby-library", "--config-id", "--timeout"}); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan task pipeline [--strm-task ID] [--cache-config ID] [--emby-library ID] [--skip-scrape] [--skip-emby] [--timeout 900]")
			}
			var strmID, cacheID int64
			if v := fs.last("--strm-task"); v != "" {
				strmID, err = parseInt64Arg(v, "--strm-task")
				if err != nil {
					return nil, err
				}
			}
			if v := fs.last("--cache-config"); v != "" {
				cacheID, err = parseInt64Arg(v, "--cache-config")
				if err != nil {
					return nil, err
				}
			}
			to, err := parseIntOpt(fs.last("--timeout"), 900)
			if err != nil {
				return nil, err
			}
			inv.Timeout = to
			inv.Req.Params = mustMarshal(pipelineParams{
				StrmTaskID:    strmID,
				CacheConfigID: cacheID,
				Library:       fs.last("--emby-library"),
				ConfigID:      fs.last("--config-id"),
				SkipScrape:    fs.has("--skip-scrape"),
				SkipEmby:      fs.has("--skip-emby"),
				Timeout:       to,
			})
		case "publish":
			if err := allow([]string{"--skip-strm", "--skip-scrape", "--skip-emby", "--detach"}, []string{"--emby-library", "--config-id", "--timeout"}); err != nil || len(subRest) == 0 {
				return nil, errors.New("用法：litepan task publish PATH... [--emby-library ID] [--skip-strm] [--skip-scrape] [--skip-emby] [--detach] [--timeout 900]")
			}
			to, err := parseIntOpt(fs.last("--timeout"), 900)
			if err != nil {
				return nil, err
			}
			inv.Timeout = to
			inv.Req.Params = mustMarshal(publishParams{
				Paths:      subRest,
				Library:    fs.last("--emby-library"),
				ConfigID:   fs.last("--config-id"),
				SkipStrm:   fs.has("--skip-strm"),
				SkipScrape: fs.has("--skip-scrape"),
				SkipEmby:   fs.has("--skip-emby"),
				Detach:     fs.has("--detach"),
				Timeout:    to,
			})
		default:
			return nil, errors.New("未知 task 子命令")
		}

	case "offline":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan offline caps|add|wait|list|rm")
		}
		sub, subRest := rest[0], rest[1:]
		inv.Req.Command = "offline " + sub
		switch sub {
		case "caps":
			if err := allow(nil, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("参数不正确")
			}
		case "add":
			if err := allow([]string{"--wait"}, []string{"--dest", "-d", "--provider", "--timeout"}); err != nil || len(subRest) == 0 {
				return nil, errors.New("用法：litepan offline add URL... [--dest PATH] [--wait] [--timeout 1800]")
			}
			to, err := parseIntOpt(fs.last("--timeout"), 1800)
			if err != nil {
				return nil, err
			}
			inv.Wait = fs.has("--wait")
			inv.Timeout = to
			inv.Req.Params = mustMarshal(offlineAddParams{
				URLs:         subRest,
				Dest:         fs.last("--dest", "-d"),
				ProviderKind: fs.last("--provider"),
			})
		case "wait":
			if err := allow(nil, []string{"--timeout"}); err != nil || len(subRest) == 0 {
				return nil, errors.New("用法：litepan offline wait TASK_ID... [--timeout 1800]")
			}
			to, err := parseIntOpt(fs.last("--timeout"), 1800)
			if err != nil {
				return nil, err
			}
			inv.Timeout = to
			inv.OfflineWait = subRest
		case "list":
			if err := allow([]string{"--refresh"}, nil); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan offline list [--refresh]")
			}
			inv.Req.Refresh = fs.has("--refresh")
		case "rm":
			if err := allow(nil, nil); err != nil || len(subRest) == 0 {
				return nil, errors.New("用法：litepan offline rm TASK_ID...")
			}
			inv.Req.Params = mustMarshal(offlineRMParams{TaskIDs: subRest})
		default:
			return nil, errors.New("未知 offline 子命令")
		}

	case "upload":
		if len(rest) == 0 {
			return nil, errors.New("用法：litepan upload add|list|pause|resume|rm|clean|concurrency")
		}
		sub, subRest := rest[0], rest[1:]
		inv.Req.Command = "upload " + sub
		switch sub {
		case "add":
			if err := allow(
				[]string{"-r", "--recursive", "--flat", "--keep-junk", "--no-create", "--commit", "--no-wait"},
				[]string{"--dest", "-d", "--name", "--on-conflict", "--include", "--exclude", "--timeout", "--interval", "--retry"},
			); err != nil || len(subRest) == 0 || fs.last("--dest", "-d") == "" {
				return nil, errors.New("用法：litepan upload add SOURCE... --dest PATH [-r] [--flat] [--name N] [--on-conflict overwrite|skip|rename] [--commit]")
			}
			var timeoutF, intervalF float64
			if v := fs.last("--timeout"); v != "" {
				timeoutF, err = strconv.ParseFloat(v, 64)
				if err != nil || timeoutF < 0 {
					return nil, errors.New("--timeout 无效")
				}
			}
			intervalF = 3
			if v := fs.last("--interval"); v != "" {
				intervalF, err = strconv.ParseFloat(v, 64)
				if err != nil || intervalF <= 0 {
					return nil, errors.New("--interval 无效")
				}
			}
			retryN, err := parseIntOpt(fs.last("--retry"), 2)
			if err != nil || retryN < 0 {
				return nil, errors.New("--retry 无效")
			}
			inv.UploadAdd = &uploadAddOpts{
				Sources:    subRest,
				Dest:       fs.last("--dest", "-d"),
				Recursive:  fs.has("-r", "--recursive"),
				Flat:       fs.has("--flat"),
				Name:       fs.last("--name"),
				OnConflict: fs.last("--on-conflict"),
				Include:    fs.all("--include"),
				Exclude:    fs.all("--exclude"),
				KeepJunk:   fs.has("--keep-junk"),
				NoCreate:   fs.has("--no-create"),
				Commit:     fs.has("--commit"),
				NoWait:     fs.has("--no-wait"),
				Timeout:    timeoutF,
				Interval:   intervalF,
				Retry:      retryN,
			}
		case "list":
			if err := allow([]string{"--active", "--all"}, []string{"--status", "--limit", "-n"}); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan upload list [--status S] [--active] [--all] [--limit N]")
			}
			lim, err := parseIntOpt(fs.last("--limit", "-n"), 50)
			if err != nil {
				return nil, err
			}
			inv.Req.Params = mustMarshal(uploadListParams{
				Statuses:    fs.all("--status"),
				Active:      fs.has("--active"),
				AllAccounts: fs.has("--all"),
				Limit:       lim,
			})
		case "pause", "resume":
			if err := allow(nil, nil); err != nil || len(subRest) == 0 {
				return nil, fmt.Errorf("用法：litepan upload %s TASK_ID...", sub)
			}
			inv.Req.Params = mustMarshal(uploadTaskIDsParams{TaskIDs: subRest})
		case "rm":
			if err := allow([]string{"--delete-file"}, nil); err != nil || len(subRest) == 0 {
				return nil, errors.New("用法：litepan upload rm TASK_ID... [--delete-file]")
			}
			inv.Req.Params = mustMarshal(uploadTaskIDsParams{TaskIDs: subRest, DeleteFile: fs.has("--delete-file")})
		case "clean":
			if err := allow([]string{"--all"}, []string{"--status"}); err != nil || len(subRest) != 0 {
				return nil, errors.New("用法：litepan upload clean [--status S] [--all]")
			}
			inv.Req.Params = mustMarshal(uploadCleanParams{Statuses: fs.all("--status"), AllAccounts: fs.has("--all")})
		case "concurrency":
			if err := allow(nil, nil); err != nil || len(subRest) > 1 {
				return nil, errors.New("用法：litepan upload concurrency [VALUE]")
			}
			var cp uploadConcurrencyParams
			if len(subRest) == 1 {
				v, err := strconv.Atoi(subRest[0])
				if err != nil {
					return nil, errors.New("并发数必须是整数")
				}
				cp.Value = &v
			}
			inv.Req.Params = mustMarshal(cp)
		default:
			return nil, errors.New("未知 upload 子命令")
		}

	default:
		return nil, errors.New("参数不正确，请查看 litepan --help")
	}
	return inv, nil
}

func parseTMDB(
	fs *flagScanner,
	rest []string,
	inv *cliInvocation,
	allow func([]string, []string) error,
	parseIntOpt func(string, int) (int, error),
	parseOptIntPtr func(string) (*int, error),
) error {
	if len(rest) == 0 {
		return errors.New("用法：litepan tmdb search|show|season|name|langs|login")
	}
	sub, subRest := rest[0], rest[1:]
	inv.Req.Command = "tmdb " + sub
	switch sub {
	case "search":
		if err := allow([]string{"--translations"}, []string{"--type", "-t", "--year", "--lang", "--language", "-l", "--limit", "-n"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan tmdb search QUERY [--type multi|tv|movie] [--year YYYY] [--lang LANG] [--limit N] [--translations]")
		}
		yr, err := parseOptIntPtr(fs.last("--year"))
		if err != nil {
			return err
		}
		lim, err := parseIntOpt(fs.last("--limit", "-n"), 10)
		if err != nil || lim < 1 {
			return errors.New("--limit 必须是正整数")
		}
		inv.Req.Params = mustMarshal(tmdbSearchParams{
			Query:        subRest[0],
			MediaType:    fs.last("--type", "-t"),
			Year:         yr,
			Language:     fs.last("--lang", "--language", "-l"),
			Limit:        lim,
			Translations: fs.has("--translations"),
		})
	case "show":
		if err := allow([]string{"--no-titles"}, []string{"--type", "-t"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan tmdb show TMDB_ID [--type tv|movie] [--no-titles]")
		}
		id, err := strconv.Atoi(subRest[0])
		if err != nil || id <= 0 {
			return errors.New("TMDB ID 必须是正整数")
		}
		inv.Req.Params = mustMarshal(tmdbShowParams{
			TMDBID:    id,
			MediaType: fs.last("--type", "-t"),
			NoTitles:  fs.has("--no-titles"),
		})
	case "season":
		if err := allow(nil, []string{"--lang", "--language", "-l"}); err != nil || len(subRest) != 2 {
			return errors.New("用法：litepan tmdb season TMDB_ID SEASON [--lang LANG]")
		}
		id, err := strconv.Atoi(subRest[0])
		if err != nil || id <= 0 {
			return errors.New("TMDB ID 必须是正整数")
		}
		sn, err := strconv.Atoi(subRest[1])
		if err != nil || sn < 0 {
			return errors.New("季号必须是非负整数")
		}
		inv.Req.Params = mustMarshal(tmdbSeasonParams{
			TMDBID:       id,
			SeasonNumber: sn,
			Language:     fs.last("--lang", "--language", "-l"),
		})
	case "name":
		if err := allow(nil, []string{"--type", "-t", "--lang", "--language", "-l", "--season", "-s", "--ext"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan tmdb name TMDB_ID [--type tv|movie] [--lang LANG] [--season N] [--ext .mkv]")
		}
		id, err := strconv.Atoi(subRest[0])
		if err != nil || id <= 0 {
			return errors.New("TMDB ID 必须是正整数")
		}
		sn, err := parseOptIntPtr(fs.last("--season", "-s"))
		if err != nil {
			return err
		}
		inv.Req.Params = mustMarshal(tmdbNameParams{
			TMDBID:    id,
			MediaType: fs.last("--type", "-t"),
			Language:  fs.last("--lang", "--language", "-l"),
			Season:    sn,
			Ext:       fs.last("--ext"),
		})
	case "langs":
		if err := allow(nil, nil); err != nil || len(subRest) != 0 {
			return errors.New("tmdb langs 不接受额外参数")
		}
	case "login":
		if err := allow(nil, []string{"--token"}); err != nil || len(subRest) != 0 {
			return errors.New("用法：litepan tmdb login [--token TOKEN]（或通过 stdin 管道传入）")
		}
		inv.TMDBTokenFlag = fs.last("--token")
	default:
		return errors.New("未知 tmdb 子命令")
	}
	return nil
}

func parseSource(
	fs *flagScanner,
	rest []string,
	inv *cliInvocation,
	allow func([]string, []string) error,
	parseIntOpt func(string, int) (int, error),
) error {
	if len(rest) == 0 {
		return errors.New("用法：litepan source list|enable|disable|set|register|unregister|health|search")
	}
	sub, subRest := rest[0], rest[1:]
	inv.Req.Command = "source " + sub
	switch sub {
	case "list", "health":
		if err := allow(nil, nil); err != nil || len(subRest) != 0 {
			return errors.New("参数不正确")
		}
	case "enable", "disable":
		if err := allow(nil, nil); err != nil || len(subRest) != 1 {
			return fmt.Errorf("用法：litepan source %s NAME", sub)
		}
		inv.Req.Params = mustMarshal(sourceToggleParams{Name: subRest[0], Enabled: sub == "enable"})
	case "set":
		if err := allow(nil, []string{"--unset"}); err != nil || len(subRest) == 0 {
			return errors.New("用法：litepan source set NAME [KEY=VALUE]... [--unset KEY]")
		}
		pairs := map[string]string{}
		for _, kv := range subRest[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || strings.TrimSpace(k) == "" {
				return fmt.Errorf("选项须为 KEY=VALUE 形式：%s", kv)
			}
			pairs[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
		inv.Req.Params = mustMarshal(sourceSetParams{
			Name:  subRest[0],
			Set:   pairs,
			Unset: fs.all("--unset"),
		})
	case "register":
		if err := allow(nil, []string{"--kind", "--target", "--categories", "--description"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan source register NAME --kind exec|http --target PATH|URL [--categories anime,movie,tv]")
		}
		var cats []string
		for _, raw := range fs.all("--categories") {
			for _, part := range strings.Split(raw, ",") {
				if p := strings.TrimSpace(part); p != "" {
					cats = append(cats, p)
				}
			}
		}
		inv.Req.Params = mustMarshal(sourceRegisterParams{
			Name:        subRest[0],
			Kind:        fs.last("--kind"),
			Target:      fs.last("--target"),
			Description: fs.last("--description"),
			Categories:  cats,
		})
	case "unregister":
		if err := allow(nil, nil); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan source unregister NAME")
		}
		inv.Req.Params = mustMarshal(sourceToggleParams{Name: subRest[0]})
	case "search":
		if err := allow([]string{"--raw"}, []string{"--category", "-c", "--provider", "-p", "--page", "--sort-by"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan source search QUERY [--category anime|movie|tv|adult] [--provider NAME] [--page N] [--sort-by S] [--raw]")
		}
		page, err := parseIntOpt(fs.last("--page"), 1)
		if err != nil || page < 1 {
			return errors.New("--page 必须是正整数")
		}
		inv.Req.Params = mustMarshal(sourceSearchParams{
			Query:     subRest[0],
			Category:  fs.last("--category", "-c"),
			Providers: fs.all("--provider", "-p"),
			Page:      page,
			SortBy:    fs.last("--sort-by"),
			Raw:       fs.has("--raw"),
		})
	default:
		return errors.New("未知 source 子命令")
	}
	return nil
}

func parseAnime(
	fs *flagScanner,
	rest []string,
	inv *cliInvocation,
	allow func([]string, []string) error,
	parseIntOpt func(string, int) (int, error),
) error {
	if len(rest) == 0 {
		return errors.New("用法：litepan anime search|resolve|health")
	}
	sub, subRest := rest[0], rest[1:]
	inv.Req.Command = "anime " + sub
	switch sub {
	case "search":
		if err := allow(nil, []string{"--source", "-s", "--sort-by", "--page", "--scope-pages", "--filter", "--group-by", "--format"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan anime search QUERY [--source nyaa|anime_garden|sukebei] [--sort-by S] [--page N] [--filter K=V]")
		}
		page, err := parseIntOpt(fs.last("--page"), 1)
		if err != nil || page < 1 {
			return errors.New("--page 必须是正整数")
		}
		scopePages, err := parseIntOpt(fs.last("--scope-pages"), 0)
		if err != nil || scopePages < 0 {
			return errors.New("--scope-pages 必须是非负整数")
		}
		inv.Req.Params = mustMarshal(animeSearchParams{
			Query:      subRest[0],
			Source:     fs.last("--source", "-s"),
			SortBy:     fs.last("--sort-by"),
			Page:       page,
			ScopePages: scopePages,
			Filters:    fs.all("--filter"),
			GroupBy:    fs.last("--group-by"),
			Format:     fs.last("--format"),
		})
	case "resolve":
		if err := allow(nil, nil); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan anime resolve QUERY")
		}
		inv.Req.Params = mustMarshal(animeResolveParams{Query: subRest[0]})
	case "health":
		if err := allow(nil, nil); err != nil || len(subRest) != 0 {
			return errors.New("anime health 不接受额外参数")
		}
	default:
		return errors.New("未知 anime 子命令")
	}
	return nil
}

func parseSub(
	fs *flagScanner,
	rest []string,
	inv *cliInvocation,
	allow func([]string, []string) error,
	parseIntOpt func(string, int) (int, error),
	parseOptIntPtr func(string) (*int, error),
) error {
	if len(rest) == 0 {
		return errors.New("用法：litepan sub list|add|remove|check|run|record")
	}
	sub, subRest := rest[0], rest[1:]
	inv.Req.Command = "sub " + sub
	switch sub {
	case "list":
		if err := allow(nil, nil); err != nil || len(subRest) != 0 {
			return errors.New("sub list 不接受额外参数")
		}
	case "add":
		if err := allow(
			nil,
			[]string{"--title", "-t", "--tmdb", "--rss", "--subgroup", "--dest", "-d", "--filter", "--season", "-s", "--episode-offset", "--year", "--media-type", "--type"},
		); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan sub add ID --title TITLE --tmdb ID --rss URL [--season N] [--episode-offset K] [--filter KW] [--dest PATH]")
		}
		tid, err := strconv.Atoi(fs.last("--tmdb"))
		if err != nil || tid <= 0 {
			return errors.New("--tmdb 必须是正整数")
		}
		season, err := parseOptIntPtr(fs.last("--season", "-s"))
		if err != nil {
			return err
		}
		offset, err := parseOptIntPtr(fs.last("--episode-offset"))
		if err != nil {
			return err
		}
		yr, err := parseOptIntPtr(fs.last("--year"))
		if err != nil {
			return err
		}
		title := fs.last("--title", "-t")
		rss := fs.last("--rss")
		if title == "" || rss == "" {
			return errors.New("sub add 需要 --title、--tmdb 与 --rss")
		}
		inv.Req.Params = mustMarshal(subAddParams{
			ID:            subRest[0],
			Title:         title,
			TMDBID:        tid,
			RSSURL:        rss,
			SubgroupName:  fs.last("--subgroup"),
			TargetDir:     fs.last("--dest", "-d"),
			FilterKeyword: fs.last("--filter"),
			Season:        season,
			EpisodeOffset: offset,
			Year:          yr,
			MediaType:     fs.last("--media-type", "--type"),
		})
	case "remove":
		if err := allow(nil, nil); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan sub remove ID")
		}
		inv.Req.Params = mustMarshal(subIDParams{ID: subRest[0]})
	case "check":
		if err := allow(nil, []string{"--proxy"}); err != nil || len(subRest) > 1 {
			return errors.New("用法：litepan sub check [ID] [--proxy URL]")
		}
		id := ""
		if len(subRest) == 1 {
			id = subRest[0]
		}
		inv.Req.Params = mustMarshal(subIDParams{ID: id, Proxy: fs.last("--proxy")})
	case "run":
		if err := allow([]string{"--commit", "--publish", "--detach"}, []string{"--timeout", "--proxy"}); err != nil || len(subRest) > 1 {
			return errors.New("用法：litepan sub run [ID] [--commit] [--publish] [--detach] [--timeout 1800] [--proxy URL]")
		}
		to, err := parseIntOpt(fs.last("--timeout"), 1800)
		if err != nil || to <= 0 {
			return errors.New("--timeout 必须是正整数")
		}
		id := ""
		if len(subRest) == 1 {
			id = subRest[0]
		}
		inv.Req.Commit = fs.has("--commit")
		inv.Timeout = to
		inv.Req.Params = mustMarshal(subRunParams{
			ID:      id,
			Publish: fs.has("--publish"),
			Detach:  fs.has("--detach"),
			Timeout: to,
			Proxy:   fs.last("--proxy"),
		})
	case "record":
		if err := allow(nil, []string{"--hash", "--ep", "--episode"}); err != nil || len(subRest) != 1 || fs.last("--hash") == "" {
			return errors.New("用法：litepan sub record ID --hash INFO_HASH [--ep N]")
		}
		ep, err := parseOptIntPtr(fs.last("--ep", "--episode"))
		if err != nil {
			return err
		}
		inv.Req.Params = mustMarshal(subRecordParams{
			ID:       subRest[0],
			InfoHash: fs.last("--hash"),
			Episode:  ep,
		})
	default:
		return errors.New("未知 sub 子命令")
	}
	return nil
}

func parseGateway(
	fs *flagScanner,
	rest []string,
	inv *cliInvocation,
	allow func([]string, []string) error,
	parseIntOpt func(string, int) (int, error),
) error {
	if len(rest) == 0 {
		return errors.New("用法：litepan gateway queue|resolve|jobs|job|import")
	}
	sub, subRest := rest[0], rest[1:]
	inv.Req.Command = "gateway " + sub
	switch sub {
	case "queue":
		if err := allow(nil, []string{"--status"}); err != nil || len(subRest) > 1 {
			return errors.New("用法：litepan gateway queue [list] [--status pending|done|rejected]")
		}
		if len(subRest) == 1 && subRest[0] != "list" {
			return errors.New("用法：litepan gateway queue [list] [--status pending|done|rejected]")
		}
		inv.Req.Params = mustMarshal(gatewayQueueParams{Status: fs.last("--status")})
	case "resolve":
		if err := allow(nil, []string{"--status", "--note"}); err != nil || len(subRest) != 1 || fs.last("--status") == "" {
			return errors.New("用法：litepan gateway resolve ID --status done|rejected|pending [--note TEXT]")
		}
		inv.Req.Params = mustMarshal(gatewayResolveParams{
			ID:     subRest[0],
			Status: fs.last("--status"),
			Note:   fs.last("--note"),
		})
	case "jobs":
		if err := allow(nil, []string{"--limit", "-n"}); err != nil || len(subRest) != 0 {
			return errors.New("用法：litepan gateway jobs [--limit N]")
		}
		lim, err := parseIntOpt(fs.last("--limit", "-n"), 20)
		if err != nil {
			return err
		}
		inv.Req.Params = mustMarshal(gatewayJobsParams{Limit: lim})
	case "job":
		if err := allow(nil, nil); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan gateway job JOB_ID")
		}
		inv.Req.Params = mustMarshal(gatewayJobsParams{JobID: subRest[0]})
	case "import":
		if err := allow(nil, []string{"--queue", "--jobs", "--users"}); err != nil || len(subRest) != 0 {
			return errors.New("用法：litepan gateway import [--queue FILE] [--jobs FILE] [--users FILE]")
		}
		qf, jf, uf := fs.last("--queue"), fs.last("--jobs"), fs.last("--users")
		if qf == "" && jf == "" && uf == "" {
			return errors.New("gateway import 至少需要指定 --queue、--jobs 或 --users 之一")
		}
		inv.GatewayImportFiles = &gatewayImportFiles{QueueFile: qf, JobsFile: jf, UsersFile: uf}
	default:
		return errors.New("未知 gateway 子命令")
	}
	return nil
}

func parsePortal(
	fs *flagScanner,
	rest []string,
	inv *cliInvocation,
	allow func([]string, []string) error,
) error {
	if len(rest) < 2 || rest[0] != "user" {
		return errors.New("用法：litepan portal user list|add|del")
	}
	sub, subRest := rest[1], rest[2:]
	inv.Req.Command = "portal user " + sub
	switch sub {
	case "list":
		if err := allow(nil, nil); err != nil || len(subRest) != 0 {
			return errors.New("用法：litepan portal user list")
		}
	case "add":
		if err := allow(nil, []string{"--password", "-p"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan portal user add USERNAME [--password PASS]")
		}
		inv.Req.Params = mustMarshal(portalUserParams{Username: subRest[0], Password: fs.last("--password", "-p")})
	case "del":
		if err := allow(nil, nil); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan portal user del USERNAME")
		}
		inv.Req.Params = mustMarshal(portalUserParams{Username: subRest[0]})
	default:
		return errors.New("未知 portal user 子命令，支持 list / add / del")
	}
	return nil
}

func parseStrmScrape(
	fs *flagScanner,
	rest []string,
	inv *cliInvocation,
	allow func([]string, []string) error,
	parseIntOpt func(string, int) (int, error),
	parseInt64Arg func(string, string) (int64, error),
) error {
	if len(rest) == 0 {
		return errors.New("用法：litepan strm scrape run|stop|progress|items|rematch|rescrape|mark-normal|reindex|settings")
	}
	sub, subRest := rest[0], rest[1:]
	inv.Req.Command = "strm scrape " + sub
	switch sub {
	case "run":
		if err := allow([]string{"--wait"}, []string{"--task", "--write-mode", "--timeout"}); err != nil || len(subRest) != 0 {
			return errors.New("用法：litepan strm scrape run --task ID [--write-mode MODE] [--wait] [--timeout 900]")
		}
		tid, err := parseInt64Arg(fs.last("--task"), "--task")
		if err != nil {
			return err
		}
		to, err := parseIntOpt(fs.last("--timeout"), 900)
		if err != nil {
			return err
		}
		inv.Wait = fs.has("--wait")
		inv.Timeout = to
		inv.Req.Params = mustMarshal(scrapeRunParams{StrmTaskID: tid, WriteMode: fs.last("--write-mode")})
	case "stop", "progress", "settings":
		if err := allow(nil, nil); err != nil || len(subRest) != 0 {
			return errors.New("参数不正确")
		}
	case "items":
		if err := allow(nil, []string{"--task", "--status", "--keyword", "-k", "--media-type", "--limit", "-n", "--offset"}); err != nil || len(subRest) != 0 {
			return errors.New("用法：litepan strm scrape items --task ID [--status S] [-k KW] [--media-type T] [--limit N] [--offset N]")
		}
		tid, err := parseInt64Arg(fs.last("--task"), "--task")
		if err != nil {
			return err
		}
		lim, err := parseIntOpt(fs.last("--limit", "-n"), 50)
		if err != nil {
			return err
		}
		off, err := parseIntOpt(fs.last("--offset"), 0)
		if err != nil {
			return err
		}
		inv.Req.Params = mustMarshal(scrapeItemsParams{
			StrmTaskID: tid,
			Status:     fs.last("--status"),
			Keyword:    fs.last("--keyword", "-k"),
			MediaType:  fs.last("--media-type"),
			Limit:      lim,
			Offset:     off,
		})
	case "rematch":
		if err := allow(nil, []string{"--task", "--tmdb", "--type", "-t", "--title", "--year"}); err != nil || len(subRest) != 1 || fs.last("--tmdb") == "" {
			return errors.New("用法：litepan strm scrape rematch ITEM_ID --tmdb ID --task TASK_ID [--type tv|movie] [--title T] [--year Y]")
		}
		tid, err := parseInt64Arg(fs.last("--task"), "--task")
		if err != nil {
			return err
		}
		var yearPtr *int
		if yraw := fs.last("--year"); yraw != "" {
			y, err := strconv.Atoi(yraw)
			if err != nil {
				return errors.New("--year 必须是整数")
			}
			yearPtr = &y
		}
		inv.Req.Params = mustMarshal(scrapeRematchParams{
			StrmTaskID: tid,
			ItemID:     subRest[0],
			TMDBID:     fs.last("--tmdb"),
			MediaType:  fs.last("--type", "-t"),
			Title:      fs.last("--title"),
			Year:       yearPtr,
		})
	case "rescrape":
		if err := allow(nil, []string{"--task"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan strm scrape rescrape ITEM_ID --task TASK_ID")
		}
		tid, err := parseInt64Arg(fs.last("--task"), "--task")
		if err != nil {
			return err
		}
		inv.Req.Params = mustMarshal(scrapeItemParams{StrmTaskID: tid, ItemID: subRest[0]})
	case "mark-normal":
		if err := allow([]string{"--clear-match"}, []string{"--task"}); err != nil || len(subRest) != 1 {
			return errors.New("用法：litepan strm scrape mark-normal ITEM_ID --task TASK_ID [--clear-match]")
		}
		tid, err := parseInt64Arg(fs.last("--task"), "--task")
		if err != nil {
			return err
		}
		inv.Req.Params = mustMarshal(scrapeItemParams{StrmTaskID: tid, ItemID: subRest[0], ClearMatch: fs.has("--clear-match")})
	case "reindex":
		if err := allow(nil, []string{"--task"}); err != nil || len(subRest) != 0 {
			return errors.New("用法：litepan strm scrape reindex --task TASK_ID")
		}
		tid, err := parseInt64Arg(fs.last("--task"), "--task")
		if err != nil {
			return err
		}
		inv.Req.Params = mustMarshal(strmTaskParams{TaskID: tid})
	default:
		return errors.New("未知 strm scrape 子命令")
	}
	return nil
}

// ---------- Transport ----------

func socketPath(dataDir string) string { return filepath.Join(dataDir, ".cli", "litepan.sock") }

func buildHTTPClient(dir, host string, timeout time.Duration) (string, http.Client, error) {
	base := "http://litepan"
	transport := &http.Transport{}
	if host == "" {
		if err := privateDir(filepath.Dir(socketPath(dir))); err != nil {
			return "", http.Client{}, err
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath(dir))
		}
	} else {
		u, err := url.Parse(host)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", http.Client{}, errors.New("远程地址需要 HTTPS，本机请使用默认 Unix Socket")
		}
		base = strings.TrimRight(host, "/")
	}
	client := http.Client{
		Transport:     transport,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return base, client, nil
}

func attachRemoteCookie(req *http.Request, host string) error {
	if host == "" {
		return nil
	}
	session := firstNonEmpty(os.Getenv("LITEPAN_COOKIE"), loadRemoteConfig().Cookie)
	if session == "" {
		return errors.New("远程访问需要登录（`litepan login --host ...`）或设置 LITEPAN_COOKIE")
	}
	req.AddCookie(&http.Cookie{Name: "admin_session", Value: session})
	return nil
}

func call(dir, host string, r Request) (json.RawMessage, error) {
	return callWithTimeout(dir, host, r, 2*time.Minute)
}

func callWithTimeout(dir, host string, r Request, timeout time.Duration) (json.RawMessage, error) {
	base, client, err := buildHTTPClient(dir, host, timeout)
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()

	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", base+"/api/cli", bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("服务地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	if err := attachRemoteCookie(req, host); err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	var result struct {
		Success bool
		Data    json.RawMessage
		Message string
	}
	if err == nil {
		defer resp.Body.Close()
	}
	if err != nil || json.NewDecoder(resp.Body).Decode(&result) != nil {
		if r.Commit && r.Command == "share save" {
			return nil, errors.New("转存结果未知，请先检查目标目录")
		}
		return nil, errors.New("无法连接内置 CLI，请确认服务运行中并使用相同的数据目录")
	}
	if !result.Success || resp.StatusCode != 200 {
		if result.Message == "" {
			return nil, errors.New("LitePan 请求失败")
		}
		return nil, errors.New(result.Message)
	}
	return result.Data, nil
}

// ---------- Main CLI Entrypoint ----------

func Run(dir string, args []string) int {
	// Early interception for --skill [ref], --help / -h (command-aware), and --version / -V.
	for i, a := range args {
		if a == "--" {
			break
		}
		if a == "--skill" {
			ref := ""
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				ref = args[i+1]
			}
			text, err := readSkill(ref)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Print(text)
			if !strings.HasSuffix(text, "\n") {
				fmt.Println()
			}
			return 0
		}
		if strings.HasPrefix(a, "--skill=") {
			text, err := readSkill(strings.TrimPrefix(a, "--skill="))
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Print(text)
			if !strings.HasSuffix(text, "\n") {
				fmt.Println()
			}
			return 0
		}
		if a == "--help" || a == "-h" {
			cmd := ""
			for _, w := range args {
				if w == "--" {
					break
				}
				if !strings.HasPrefix(w, "-") {
					cmd = w
					break
				}
			}
			fmt.Print(helpFor(cmd))
			return 0
		}
		if a == "--version" || a == "-V" {
			fmt.Println("litepan", buildinfo.Version)
			return 0
		}
	}

	jsonMode := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--json" {
			jsonMode = true
		}
	}
	fail := func(err error) int {
		if jsonMode {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"success": false, "error": err.Error()})
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		return 1
	}

	inv, err := parseCLI(args)
	if err != nil {
		return fail(err)
	}
	r := inv.Req
	host := inv.Host

	// Pure client-side / offline commands
	if inv.SkillAction != "" {
		return runSkillCommand(inv, fail)
	}
	if inv.ExplainOffline != nil {
		raw := mustMarshal(explainName(inv.ExplainOffline.Target, ""))
		if inv.JSON {
			fmt.Println(string(raw))
		} else if !inv.Quiet {
			printHuman("explain", raw)
		}
		return 0
	}
	if inv.ValidatePlanFile != "" {
		res, verr := validatePlanFileClient(inv.ValidatePlanFile, os.ReadFile)
		if verr != nil {
			return fail(verr)
		}
		raw := mustMarshal(res)
		if inv.JSON {
			fmt.Println(string(raw))
		} else if !inv.Quiet {
			printHuman("organize validate", raw)
		}
		return 0
	}
	if inv.LoginOpts != nil {
		res, lerr := runLoginClient(*inv.LoginOpts)
		if lerr != nil {
			return fail(lerr)
		}
		emitRendered("login", res, inv.JSON, inv.Quiet)
		return 0
	}
	if inv.LogoutOnly {
		res, lerr := runLogoutClient()
		if lerr != nil {
			return fail(lerr)
		}
		emitRendered("logout", res, inv.JSON, inv.Quiet)
		return 0
	}
	if r.Command == "config" {
		return runConfigCommand(dir, host, inv, fail)
	}

	// Local-only secret management checks
	if host != "" && (r.Command == "share login" || r.Command == "share logout" || r.Command == "tmdb login" ||
		r.Command == "gateway import" || strings.HasPrefix(r.Command, "portal user ")) {
		return fail(errors.New("请在服务端本机管理敏感凭据与门户账号，并取消 LITEPAN_HOST 或 --host"))
	}
	if inv.GatewayImportFiles != nil {
		var imp gatewayImportParams
		if f := inv.GatewayImportFiles.QueueFile; f != "" {
			raw, rerr := os.ReadFile(f)
			if rerr != nil {
				return fail(fmt.Errorf("读取 queue 文件失败：%w", rerr))
			}
			if err := json.Unmarshal(raw, &imp.QueueItems); err != nil {
				return fail(fmt.Errorf("解析 queue JSON 失败：%w", err))
			}
		}
		if f := inv.GatewayImportFiles.JobsFile; f != "" {
			raw, rerr := os.ReadFile(f)
			if rerr != nil {
				return fail(fmt.Errorf("读取 jobs 文件失败：%w", rerr))
			}
			if err := json.Unmarshal(raw, &imp.Jobs); err != nil {
				return fail(fmt.Errorf("解析 jobs JSON 失败：%w", err))
			}
		}
		if f := inv.GatewayImportFiles.UsersFile; f != "" {
			raw, rerr := os.ReadFile(f)
			if rerr != nil {
				return fail(fmt.Errorf("读取 users 文件失败：%w", rerr))
			}
			if err := json.Unmarshal(raw, &imp.Users); err != nil {
				return fail(fmt.Errorf("解析 users JSON 失败：%w", err))
			}
		}
		r.Params = mustMarshal(imp)
	}
	if r.Command == "tmdb login" {
		tok := strings.TrimSpace(inv.TMDBTokenFlag)
		if tok == "" {
			info, serr := os.Stdin.Stat()
			if serr != nil || info.Mode()&os.ModeCharDevice != 0 {
				return fail(errors.New("请使用 --token 或通过管道传入 TMDB Token"))
			}
			b, rerr := io.ReadAll(io.LimitReader(os.Stdin, 8193))
			if rerr != nil || len(b) > 8192 {
				return fail(errors.New("标准输入读取失败或超过 8 KiB"))
			}
			tok = strings.TrimSpace(string(b))
		}
		r.Text = tok
	}
	if r.Command == "share login" || (r.Text == "-" && strings.HasPrefix(r.Command, "share ")) {
		if r.Command == "share login" {
			if info, err := os.Stdin.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
				return fail(errors.New("请用管道传入 Cookie，避免终端回显"))
			}
		}
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
		if err != nil || len(b) > 65536 {
			return fail(errors.New("标准输入读取失败或超过 64 KiB"))
		}
		r.Text = strings.TrimSpace(string(b))
	}

	// Read local plan file for organize apply
	if inv.ApplyPlanFile != "" {
		var rawPlan []byte
		var rerr error
		if inv.ApplyPlanFile == "-" {
			rawPlan, rerr = io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
		} else {
			rawPlan, rerr = os.ReadFile(inv.ApplyPlanFile)
		}
		if rerr != nil {
			return fail(fmt.Errorf("读取计划文件失败：%w", rerr))
		}
		var doc PlanDocument
		if err := json.Unmarshal(rawPlan, &doc); err != nil {
			return fail(fmt.Errorf("计划文件不是合法 JSON：%w", err))
		}
		v := inv.ApplyVerify
		r.Params = mustMarshal(organizeApplyParams{
			Plan:      doc,
			Verify:    &v,
			KeepGoing: inv.ApplyKeepGoing,
			Publish:   inv.ApplyPublish,
			Detach:    inv.ApplyDetach,
			Title:     inv.ApplyTitle,
		})
	}

	// Client-orchestrated commands
	if inv.UploadAdd != nil {
		out, err := runUploadAddClient(dir, host, r.Account, *inv.UploadAdd, inv.JSON, inv.Quiet)
		if err != nil {
			return fail(err)
		}
		emitOutput(out, inv.JSON, inv.Quiet)
		if failed, _ := out["failed"].(int); failed > 0 {
			return 1
		}
		return 0
	}
	if r.Command == "offline wait" {
		ok, out := waitOfflineClient(dir, host, r.Account, inv.OfflineWait, inv.Timeout, inv.JSON, inv.Quiet)
		emitOutput(out, inv.JSON, inv.Quiet)
		if !ok {
			return 1
		}
		return 0
	}
	if r.Command == "cache clear" && !inv.ConfirmYes && !inv.JSON {
		return fail(errors.New("清空缓存会触发下次列目录全部回源，请加 --yes 确认"))
	}

	timeout := 2 * time.Minute
	if inv.Timeout > 0 && (r.Command == "task publish" || r.Command == "task pipeline" || r.Command == "organize apply" || r.Command == "sub run") {
		timeout = time.Duration(inv.Timeout+60) * time.Second
	}
	data, err := callWithTimeout(dir, host, r, timeout)
	if err != nil {
		return fail(err)
	}

	// Write plan JSON to file when organize plan -o FILE is used
	if r.Command == "organize plan" && inv.PlanOutFile != "" {
		var pretty any
		formatted := data
		if json.Unmarshal(data, &pretty) == nil {
			if b, merr := json.MarshalIndent(pretty, "", "  "); merr == nil {
				formatted = append(b, '\n')
			}
		}
		if werr := os.WriteFile(inv.PlanOutFile, formatted, 0o644); werr != nil {
			return fail(fmt.Errorf("写入计划文件失败：%w", werr))
		}
		var doc PlanDocument
		_ = json.Unmarshal(data, &doc)
		summary := map[string]any{"written": inv.PlanOutFile, "action_count": len(doc.Actions)}
		if inv.JSON {
			emitOutput(summary, true, inv.Quiet)
		} else if !inv.Quiet {
			fmt.Printf("written: %s  actions: %d\n", inv.PlanOutFile, len(doc.Actions))
		}
		return 0
	}

	// Client-side --wait polling for async triggers
	if inv.Wait {
		switch r.Command {
		case "strm run":
			var p strmTaskParams
			_ = json.Unmarshal(r.Params, &p)
			status, werr := waitStrmClient(dir, host, r.Account, p.TaskID, inv.Timeout, inv.JSON, inv.Quiet)
			if werr != nil {
				return fail(werr)
			}
			emitOutput(map[string]any{"success": true, "task_id": p.TaskID, "last_scan_status": status}, inv.JSON, inv.Quiet)
			return 0
		case "strm scrape run":
			prog, werr := waitScrapeClient(dir, host, r.Account, inv.Timeout, inv.JSON, inv.Quiet)
			if werr != nil {
				return fail(werr)
			}
			emitOutput(map[string]any{"success": true, "progress": prog}, inv.JSON, inv.Quiet)
			return 0
		case "offline add":
			var addResp struct {
				TaskIDs   []string `json:"task_ids"`
				Unmatched []string `json:"unmatched"`
			}
			_ = json.Unmarshal(data, &addResp)
			if len(addResp.TaskIDs) == 0 {
				return fail(errors.New("找不到本次提交的任务记录，建议用 `litepan offline list` 查看"))
			}
			ok, out := waitOfflineClient(dir, host, r.Account, addResp.TaskIDs, inv.Timeout, inv.JSON, inv.Quiet)
			if len(addResp.Unmatched) > 0 {
				out["unmatched"] = addResp.Unmatched
				out["success"] = false
				ok = false
			}
			emitOutput(out, inv.JSON, inv.Quiet)
			if !ok {
				return 1
			}
			return 0
		}
	}

	if inv.JSON {
		fmt.Println(string(data))
	} else if !inv.Quiet {
		printHuman(r.Command, data)
	}

	return exitCodeForData(r.Command, data)
}

func runSkillCommand(inv *cliInvocation, fail func(error) int) int {
	switch inv.SkillAction {
	case "list":
		refs := listSkillReferences()
		res := map[string]any{"count": len(refs), "references": refs}
		emitRendered("skill list", res, inv.JSON, inv.Quiet)
		return 0
	case "install":
		res, err := skillInstall(inv.SkillTarget, inv.SkillStub, inv.SkillForce)
		if err != nil {
			return fail(err)
		}
		emitRendered("skill install", res, inv.JSON, inv.Quiet)
		return 0
	case "status":
		res := skillStatus(inv.SkillRoots)
		emitRendered("skill status", res, inv.JSON, inv.Quiet)
		if ok, _ := res["ok"].(bool); !ok {
			return 1
		}
		return 0
	default:
		return fail(errors.New("unknown skill subcommand"))
	}
}

func runConfigCommand(dir, host string, inv *cliInvocation, fail func(error) int) int {
	rc := loadRemoteConfig()
	localChanged := false
	if inv.ConfigClearHost {
		rc.Host = ""
		host = ""
		localChanged = true
	}
	if inv.ConfigSetHost != nil {
		u, err := url.Parse(*inv.ConfigSetHost)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fail(errors.New("--set-host 需要 HTTPS 地址（或使用 --clear-host 切回本机 Unix Socket）"))
		}
		rc.Host = strings.TrimRight(*inv.ConfigSetHost, "/")
		host = rc.Host
		localChanged = true
	}
	if inv.ConfigSetAccount != nil {
		rc.AccountID = *inv.ConfigSetAccount
		localChanged = true
	}
	if localChanged {
		if err := saveRemoteConfig(rc); err != nil {
			return fail(err)
		}
	}

	merged := map[string]any{
		"remote_host":        rc.Host,
		"remote_logged_in":   rc.Cookie != "",
		"default_account_id": max64(rc.AccountID, 1),
		"config_dir":         cliConfigDir(),
	}

	if inv.ConfigServerMut {
		data, err := callWithTimeout(dir, host, inv.Req, 30*time.Second)
		if err != nil {
			return fail(err)
		}
		var srv map[string]any
		if json.Unmarshal(data, &srv) == nil {
			for k, v := range srv {
				merged[k] = v
			}
		}
	} else if !localChanged {
		if data, err := callWithTimeout(dir, host, inv.Req, 15*time.Second); err == nil {
			var srv map[string]any
			if json.Unmarshal(data, &srv) == nil {
				for k, v := range srv {
					merged[k] = v
				}
			}
			merged["server_reachable"] = true
		} else {
			merged["server_reachable"] = false
		}
	}

	emitRendered("config", merged, inv.JSON, inv.Quiet)
	return 0
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func emitRendered(cmd string, v any, jsonMode, quiet bool) {
	b, _ := json.Marshal(v)
	if jsonMode {
		fmt.Println(string(b))
		return
	}
	if !quiet {
		printHuman(cmd, b)
	}
}

func emitOutput(v any, jsonMode, quiet bool) {
	b, _ := json.Marshal(v)
	if jsonMode {
		fmt.Println(string(b))
		return
	}
	if !quiet {
		printHuman("", b)
	}
}

func exitCodeForData(cmd string, data json.RawMessage) int {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return 0
	}
	switch cmd {
	case "doctor":
		if counts, ok := m["counts"].(map[string]any); ok {
			if n, ok := counts["error"].(float64); ok && n > 0 {
				return 1
			}
		}
	case "organize apply":
		if ok, exists := m["ok"].(bool); exists && !ok {
			return 1
		}
		if proj, ok := m["projected"].(map[string]any); ok {
			if n, ok := proj["conflict_count"].(float64); ok && n > 0 {
				return 1
			}
		}
		if pub, ok := m["publish"].(map[string]any); ok {
			if n, ok := pub["failed"].(float64); ok && n > 0 {
				return 1
			}
		}
	case "source search", "source health":
		if ok, exists := m["success"].(bool); exists && !ok {
			return 1
		}
	case "sub run":
		if failed, ok := m["failed"].(bool); ok && failed {
			return 1
		}
		if pub, ok := m["publish"].(map[string]any); ok {
			if n, ok := pub["failed"].(float64); ok && n > 0 {
				return 1
			}
		}
	case "task health":
		if n, ok := m["problem_count"].(float64); ok && n > 0 {
			return 1
		}
	case "task publish", "task pipeline":
		if n, ok := m["failed"].(float64); ok && n > 0 {
			return 1
		}
	case "cache refresh":
		if ts, ok := m["too_soon"].(bool); ok && ts {
			return 1
		}
	case "mkdir", "mv", "rename", "rm", "organize undo":
		if ok, exists := m["ok"].(bool); exists && !ok {
			return 1
		}
	case "upload pause", "upload resume", "upload rm", "offline rm":
		if ok, exists := m["success"].(bool); exists && !ok {
			return 1
		}
	}
	return 0
}

// ---------- Client-side polling helpers ----------

func waitStrmClient(dir, host string, account, taskID int64, timeoutSec int, jsonMode, quiet bool) (string, error) {
	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(3 * time.Second)
		raw, err := callWithTimeout(dir, host, Request{Command: "strm list", Account: account}, 30*time.Second)
		if err != nil {
			return "", err
		}
		var resp struct {
			Tasks []struct {
				ID             int64  `json:"id"`
				Status         string `json:"status"`
				LastScanStatus string `json:"last_scan_status"`
				IsScanning     bool   `json:"is_scanning"`
				ScanPhase      string `json:"scan_phase"`
				ScannedDirs    int    `json:"scanned_dirs"`
				ScannedFiles   int    `json:"scanned_files"`
				ErrorMessage   string `json:"error_message"`
			} `json:"tasks"`
		}
		if json.Unmarshal(raw, &resp) != nil {
			continue
		}
		var found bool
		for _, t := range resp.Tasks {
			if t.ID != taskID {
				continue
			}
			found = true
			running := t.IsScanning || t.Status == "running"
			if !running {
				st := t.LastScanStatus
				if st == "failed" || st == "protected" || st == "partial" || st == "stopped" || st == "error" {
					return st, fmt.Errorf("STRM 任务 %d 状态 %s，%s", taskID, st, t.ErrorMessage)
				}
				return firstNonEmpty(st, "success"), nil
			}
			if !quiet && !jsonMode {
				fmt.Fprintf(os.Stderr, "strm scan: %s dirs=%d files=%d\n", t.ScanPhase, t.ScannedDirs, t.ScannedFiles)
			}
		}
		if !found {
			return "", fmt.Errorf("找不到 STRM 任务 %d", taskID)
		}
	}
	return "", fmt.Errorf("等待 STRM 任务 %d 超时", taskID)
}

func waitScrapeClient(dir, host string, account int64, timeoutSec int, jsonMode, quiet bool) (map[string]any, error) {
	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	var latest map[string]any
	for time.Now().Before(deadline) {
		time.Sleep(3 * time.Second)
		raw, err := callWithTimeout(dir, host, Request{Command: "strm scrape progress", Account: account}, 30*time.Second)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &latest) != nil {
			continue
		}
		running, _ := latest["running"].(bool)
		if !running {
			return latest, nil
		}
		if !quiet && !jsonMode {
			fmt.Fprintf(os.Stderr, "scrape: %v/%v\n", latest["done"], latest["total"])
		}
	}
	return latest, errors.New("等待刮削超时，任务可能仍在后台运行")
}

func waitOfflineClient(dir, host string, account int64, taskIDs []string, timeoutSec int, jsonMode, quiet bool) (bool, map[string]any) {
	tracked := map[string]bool{}
	for _, id := range taskIDs {
		tracked[id] = true
	}
	if len(tracked) == 0 {
		return true, map[string]any{"success": true, "timed_out": false, "tasks": []any{}}
	}
	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	latest := map[string]offlinedownload.Task{}
	timedOut := false
	for {
		raw, err := callWithTimeout(dir, host, Request{Command: "offline list", Account: account, Refresh: true}, 30*time.Second)
		if err == nil {
			var resp struct {
				Tasks []offlinedownload.Task `json:"tasks"`
			}
			if json.Unmarshal(raw, &resp) == nil {
				for _, t := range resp.Tasks {
					if tracked[t.TaskID] {
						latest[t.TaskID] = t
					}
				}
			}
		}
		pending := 0
		for _, id := range taskIDs {
			t, ok := latest[id]
			if !ok || t.Status == "pending" || t.Status == "running" {
				pending++
			}
		}
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			timedOut = true
			break
		}
		if !quiet && !jsonMode {
			fmt.Fprintf(os.Stderr, "offline: %d pending\n", pending)
		}
		time.Sleep(5 * time.Second)
	}
	outTasks := make([]offlinedownload.Task, 0, len(taskIDs))
	allOK := !timedOut && len(latest) == len(tracked)
	for _, id := range taskIDs {
		if t, ok := latest[id]; ok {
			outTasks = append(outTasks, t)
			if t.Status != "success" {
				allOK = false
			}
		}
	}
	return allOK, map[string]any{"success": allOK, "timed_out": timedOut, "tasks": outTasks}
}
