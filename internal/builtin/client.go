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

const usage = `litepan [serve] [--listen :5211] [--data-dir PATH] [--strm-dir PATH]
litepan status

文件操作（写操作默认预演，加 --commit 才执行并记入流水账）:
  litepan ls [PATH] [--id ID] [--refresh] [--dirs] [--parse]
  litepan tree [PATH] [--depth N] [--refresh]
  litepan find KEYWORD [--under PATH] [--depth N] [--dirs]
  litepan mkdir PATH [--commit]
  litepan mv SOURCE DEST [--id ID] [--as NAME] [--no-create] [--commit]
  litepan rename PATH NEW_NAME [--id ID] [--commit]
  litepan rm PATH... [--commit]
  litepan organize history [--limit N]
  litepan organize undo [JOURNAL_ID] [--commit]

115 分享:
  litepan share ls TEXT|- [--password CODE] [--cid ID]
  litepan share save TEXT|- --to /目录 [--password CODE] [--commit]
  litepan share login      从管道读取 Cookie，只能在服务端本机执行
  litepan share logout     清除服务端保存的分享 Cookie

缓存 / STRM / 刮削 / Emby / 发布:
  litepan cache list | refresh ID | stop ID | stats | clear [--yes]
  litepan strm list | run ID [--mode auto|full|branch] [--wait] | stop ID | toggle ID
  litepan strm settings [--set-base-url URL] | dir-status PATH | generate-here PATH
  litepan strm scrape run --task ID [--write-mode MODE] [--wait] | stop | progress
  litepan strm scrape items --task ID [--status S] [-k KW] [--media-type T] [--limit N] [--offset N]
  litepan strm scrape rematch ITEM --tmdb ID --task ID [--type tv|movie] [--title T] [--year Y]
  litepan strm scrape rescrape ITEM --task ID | mark-normal ITEM --task ID | reindex --task ID | settings
  litepan emby libraries [--config-id ID] | refresh [-l ID] [--mode M] [--config-id ID] | test | config
  litepan task list | health | job [ID] | jobs [--limit N]
  litepan task bindings [list | set PATH LIB_ID [--config-id ID] | rm PATH]
  litepan task publish PATH... [--emby-library ID] [--skip-strm] [--skip-scrape] [--skip-emby] [--detach] [--timeout 900]
  litepan task pipeline [--strm-task ID] [--cache-config ID] [--emby-library ID] [--skip-scrape] [--skip-emby]

离线与上传:
  litepan offline caps | list [--refresh] | rm TASK_ID...
  litepan offline add URL... [--dest PATH] [--provider native|builtin] [--wait] [--timeout 1800]
  litepan offline wait TASK_ID... [--timeout 1800]
  litepan upload add SRC... --dest PATH [-r] [--flat] [--name N] [--on-conflict overwrite|skip|rename] [--commit]
  litepan upload list [--status S] [--active] [--all] [--limit N]
  litepan upload pause|resume|rm TASK_ID... [--delete-file] | clean [--status S] [--all] | concurrency [N]

通用选项（可放任意位置）:
  --account ID（默认 1）  --json  --quiet/-q  --host https://...（默认本机 Unix Socket）
`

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
		if a == "-" || !strings.HasPrefix(a, "-") {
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
			if i >= len(args) || args[i] == "" || (strings.HasPrefix(args[i], "-") && args[i] != "-") {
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
}

func parseCLI(args []string) (*cliInvocation, error) {
	fs, err := scanFlags(args, allValuedFlags)
	if err != nil {
		return nil, err
	}
	inv := &cliInvocation{
		Host:  os.Getenv("LITEPAN_HOST"),
		JSON:  fs.has("--json"),
		Quiet: fs.has("--quiet", "-q"),
	}
	if h := fs.last("--host"); h != "" {
		inv.Host = h
	}
	accStr := os.Getenv("LITEPAN_ACCOUNT_ID")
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
			return nil, errors.New("用法：litepan organize history|undo")
		}
		switch rest[0] {
		case "history":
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
			return nil, errors.New("未知 organize 子命令，当前支持 history / undo")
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
	session := os.Getenv("LITEPAN_COOKIE")
	if session == "" {
		return errors.New("远程访问需要 LITEPAN_COOKIE 管理员会话")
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
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--help" || a == "-h" {
			fmt.Print(usage)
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

	if host != "" && (r.Command == "share login" || r.Command == "share logout") {
		return fail(errors.New("请在服务端本机管理分享凭据，并取消 LITEPAN_HOST"))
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
	if inv.Timeout > 0 && (r.Command == "task publish" || r.Command == "task pipeline") {
		timeout = time.Duration(inv.Timeout+60) * time.Second
	}
	data, err := callWithTimeout(dir, host, r, timeout)
	if err != nil {
		return fail(err)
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
	} else {
		printHuman(r.Command, data)
	}

	// Exit code semantics matching litepan-cli
	return exitCodeForData(r.Command, data)
}

func emitOutput(v any, jsonMode, quiet bool) {
	b, _ := json.Marshal(v)
	if jsonMode {
		fmt.Println(string(b))
		return
	}
	if !quiet {
		fmt.Println(string(b))
	}
}

func exitCodeForData(cmd string, data json.RawMessage) int {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return 0
	}
	switch cmd {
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

func printHuman(cmd string, data json.RawMessage) {
	switch cmd {
	case "ls", "share ls", "share save":
		var list struct {
			Items       []Item
			Destination string
			Committed   bool
		}
		if json.Unmarshal(data, &list) == nil && list.Items != nil {
			if list.Destination != "" {
				action := "预演，未写入"
				if list.Committed {
					action = "115 已受理"
				}
				fmt.Printf("%s → %q\n", action, list.Destination)
			}
			for _, item := range list.Items {
				if item.IsDir {
					item.Name += "/"
				}
				fmt.Printf("[%s] %q  %d B\n", item.ID, item.Name, item.Size)
			}
			return
		}
	case "tree", "find":
		var resp struct {
			Items []WalkEntry `json:"items"`
		}
		if json.Unmarshal(data, &resp) == nil {
			for _, it := range resp.Items {
				suffix := ""
				if it.IsDir {
					suffix = "/"
				}
				fmt.Printf("%s%s  [%s]\n", it.Path, suffix, it.ID)
			}
			return
		}
	case "mkdir", "mv", "rename", "rm", "organize undo":
		var resp struct {
			DryRun    bool        `json:"dry_run"`
			JournalID string      `json:"journal_id"`
			Report    ApplyReport `json:"report"`
		}
		if json.Unmarshal(data, &resp) == nil && len(resp.Report.Results) > 0 {
			for _, r := range resp.Report.Results {
				fmt.Printf("[%s] %s (%s) %s%s\n", r.Status, r.ID, r.Op, r.Detail, r.Error)
			}
			if resp.JournalID != "" {
				fmt.Printf("流水账：%s（可用 `litepan organize undo %s --commit` 回滚）\n", resp.JournalID, resp.JournalID)
			}
			return
		}
	case "task publish", "task pipeline":
		var resp struct {
			JobID  string        `json:"job_id"`
			Steps  []publishStep `json:"steps"`
			Failed int           `json:"failed"`
		}
		if json.Unmarshal(data, &resp) == nil && len(resp.Steps) > 0 {
			for _, st := range resp.Steps {
				fmt.Printf("  [%s] %s  %s\n", st.Status, st.Step, st.Detail)
			}
			if resp.JobID != "" {
				fmt.Printf("任务 ID：%s（失败 %d）\n", resp.JobID, resp.Failed)
			}
			return
		}
	}
	fmt.Println(string(data))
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
				fmt.Fprintf(os.Stderr, "STRM 扫描进行中… %s 目录 %d / 文件 %d\n", t.ScanPhase, t.ScannedDirs, t.ScannedFiles)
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
			fmt.Fprintf(os.Stderr, "刮削进行中… %v/%v\n", latest["done"], latest["total"])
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
			fmt.Fprintf(os.Stderr, "仍有 %d 个离线任务进行中…\n", pending)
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
