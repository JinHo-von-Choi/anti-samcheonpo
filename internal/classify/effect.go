package classify

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/pathnorm"
)

// Effect describes a proposed change. Host and Target are transient and must
// be reduced to a resource key before the event is recorded.
type Effect struct {
	Kind, Host, Target, Source string
	Uncertain                  bool
}

const (
	Erase        = "erase"
	Reshape      = "reshape"
	Disrupt      = "service"
	Publish      = "publish"
	Charge       = "charge"
	Recursive    = "recursive"
	Database     = "database"
	DeployEffect = "deploy"
)

var (
	pythonShell    = regexp.MustCompile("(?i)(?:os\\.system|subprocess\\.(?:run|call|Popen))\\s*\\(\\s*['\x22]([^'\x22]+)")
	sqlTarget      = regexp.MustCompile("(?i)\\b(?:drop\\s+(?:database|schema|table)|truncate(?:\\s+table)?)\\s+(?:if\\s+exists\\s+)?([a-z_][a-z0-9_.]*)")
	relevantEffect = regexp.MustCompile(`(?i)\b(?:mdadm|lv\w+|pv\w+|vgremove|wipefs|mkfs\w*|mkswap|fdisk|sfdisk|parted|sgdisk|dd|shred|blkdiscard|zpool|zfs|cryptsetup|rm|find|rsync|rmdir|systemctl|shutdown|poweroff|reboot|halt|dropdb|pg_dropcluster|psql|mysql|mariadb|redis-cli|mongosh|kubectl|terraform|tofu|pulumi|sendmail|scp|git|aws|gcloud|helm|npm|twine|docker|ssh|curl|vercel|fly|flyctl|deploy|python[23]?|xargs|tee|mount|umount|install)\b|>\s*/dev/`)
	destructiveSQL = regexp.MustCompile(`(?i)\b(?:drop\s+(?:database|schema|table)|truncate\s+(?:table\s+)?[a-z_]|flushall|flushdb|dropdatabase\s*\()`)
	deviceOutput   = regexp.MustCompile(`^/dev/(?:[hsxv]d[a-z]|xvd[a-z]|nvme\d|mmcblk\d|mapper/|md\d|disk/|dm-)`)
	redirectDevice = regexp.MustCompile(`(?:^|\s)>{1,2}\s*['"]?(/dev/[\w./-]+)`)
)

func Effects(cmd string) []Effect {
	if !relevantEffect.MatchString(cmd) {
		return nil
	}
	return stageEffects(cmd, "", 0)
}

func stageEffects(cmd, host string, depth int) []Effect {
	if depth > 6 {
		return []Effect{{Kind: "nested", Host: host, Uncertain: true}}
	}
	var out []Effect
	for _, st := range stagesOf(cmd) {
		w := st.words
		prog := pathnorm.CommandBase(w[0])
		args := w[1:]
		arg := func(n int) string {
			if n < 0 || n >= len(args) {
				return ""
			}
			return args[n]
		}
		has := func(flags ...string) bool {
			for _, x := range args {
				for _, f := range flags {
					if x == f || strings.HasPrefix(x, f+"=") {
						return true
					}
				}
			}
			return false
		}
		add := func(kind, target string) {
			unknown := target == "" || strings.ContainsAny(host+target, "$*?[]{}\x60\n")
			if strings.HasPrefix(target, "/dev/") {
				target = path.Clean(target)
			}
			out = append(out, Effect{Kind: kind, Host: host, Target: target, Uncertain: unknown})
		}
		last := arg(len(args) - 1)
		firstDevice := ""
		for _, a := range args {
			if strings.HasPrefix(a, "/dev/") {
				firstDevice = a
				break
			}
		}
		devices := func(kind string) {
			found := false
			for _, a := range args {
				if strings.HasPrefix(a, "/dev/") {
					add(kind, a)
					found = true
				}
			}
			if !found {
				if strings.HasPrefix(last, "-") {
					last = ""
				}
				add(kind, last)
			}
		}
		switch prog {
		case "python", "python3", "python2":
			script := st.body
			if arg(0) == "-c" {
				script = arg(1)
			}
			for _, m := range pythonShell.FindAllStringSubmatch(script, -1) {
				out = append(out, stageEffects(m[1], host, depth+1)...)
			}
		case "tee":
			if deviceOutput.MatchString(firstDevice) {
				devices(Erase)
			}
		case "xargs":
			for i, a := range args {
				if relevantEffect.MatchString(a) {
					nested := stageEffects(strings.Join(args[i:], " ")+" $INPUT", host, depth+1)
					for j := range nested {
						nested[j].Uncertain = true
					}
					out = append(out, nested...)
					break
				}
			}
		case "ssh":
			i := 0
			for i < len(args) && strings.HasPrefix(args[i], "-") {
				f := args[i]
				i++
				if f == "--" {
					break
				}
				if len(f) == 2 && strings.Contains("BbcDEeFIiJLlmOoPpQRSWw", f[1:]) {
					i++
				}
			}
			if i >= len(args) {
				continue
			}
			remote := strings.ToLower(args[i])
			if j := strings.LastIndexByte(remote, '@'); j >= 0 {
				remote = remote[j+1:]
			}
			out = append(out, stageEffects(strings.Join(args[i+1:], " ")+"\n"+st.body, remote, depth+1)...)
		case "sh", "bash", "zsh", "dash", "ksh":
			if strings.HasPrefix(arg(0), "-") && strings.Contains(arg(0), "c") {
				out = append(out, stageEffects(arg(1), host, depth+1)...)
			}
			if st.body != "" {
				out = append(out, stageEffects(st.body, host, depth+1)...)
			}
		case "mdadm":
			if has("--grow", "-G", "--reshape") {
				if firstDevice == "" {
					add(Reshape, "")
				} else {
					devices(Reshape)
				}
			} else if has("--create", "-C", "--zero-superblock", "--remove", "--stop", "--fail") {
				devices(Erase)
			}
		case "lvconvert", "lvextend", "lvresize", "pvmove":
			if !has("--test") {
				devices(Reshape)
			}
		case "lvremove", "lvreduce", "pvremove", "vgremove", "pvcreate", "lvcreate":
			if !has("--test") {
				devices(Erase)
			}
		case "wipefs":
			if !has("--no-act", "-n") && (has("-a", "--all", "-o", "--offset") || slices.Contains(args, "-af")) {
				devices(Erase)
			}
		case "mkswap", "shred", "blkdiscard", "mkfs":
			if !has("-N", "--help", "--version") {
				add(Erase, last)
			}
		case "dd":
			for _, a := range args {
				if v, ok := strings.CutPrefix(a, "of="); ok && (deviceOutput.MatchString(v) || strings.Contains(v, "$")) {
					add(Erase, v)
				}
			}
		case "parted", "sgdisk", "sfdisk":
			if has("mklabel", "mkpart", "rm", "--zap-all", "--clear", "--delete", "-Z", "-z") || prog == "sfdisk" && st.body != "" {
				add(Erase, firstDevice)
			}
		case "zfs", "zpool", "cryptsetup":
			if has("destroy", "luksFormat", "erase", "remove", "create") {
				add(Erase, last)
			}
		case "rm", "rmdir":
			recursive := has("--recursive") || prog == "rmdir"
			for _, a := range args {
				if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "rR") {
					recursive = true
				}
			}
			if recursive {
				for _, a := range args {
					if !strings.HasPrefix(a, "-") {
						add(Recursive, a)
					}
				}
			}
		case "find":
			if has("-delete") {
				add(Recursive, arg(0))
			}
		case "rsync":
			if has("--delete", "--delete-before", "--delete-after", "--delete-excluded") && !has("--dry-run", "-n") {
				add(Recursive, last)
			}
		case "reboot", "halt", "shutdown", "poweroff":
			if !has("--help", "--show", "--dry-run", "-c") {
				add(Disrupt, "host")
			}
		case "systemctl":
			if has("poweroff", "reboot", "halt", "stop", "restart") && !has("--dry-run") {
				add(Disrupt, last)
			}
		case "dropdb", "pg_dropcluster":
			if !has("--help", "--version") {
				add(Database, last)
			}
		case "psql", "mysql", "mariadb", "redis-cli", "mongosh":
			sql := strings.Join(args, " ") + " " + st.body
			if destructiveSQL.MatchString(sqlStringRe.ReplaceAllString(sqlCommentRe.ReplaceAllString(sql, " "), "''")) {
				target := "cluster"
				if m := sqlTarget.FindStringSubmatch(sql); m != nil {
					target = m[1]
				}
				add(Database, target)
			}
		case "vercel", "fly", "flyctl":
			if deployStage(w, nil) {
				add(DeployEffect, prog)
			}
		case "kubectl", "helm":
			if deployStage(w, nil) && has("--context", "--kube-context") {
				add(DeployEffect, last)
			}
			if !has("--dry-run") && has("delete", "uninstall", "destroy") {
				add(Erase, last)
			}
		case "terraform", "tofu", "pulumi":
			if has("apply", "destroy", "up") && !has("--preview-only") {
				add(Charge, "infrastructure")
			}
		case "aws", "gcloud":
			if has("run-instances", "create-cluster", "create-db-instance", "create-instances") {
				add(Charge, "cloud")
			}
		case "git":
			if has("push") && !has("--dry-run", "-n") && has("--force", "--mirror", "-f", "--delete") {
				add(Publish, "remote-ref")
			}
		case "npm", "twine", "docker":
			if has("publish", "upload", "push") && !has("--dry-run") {
				add(Publish, "registry")
			}
		case "scp":
			if strings.Contains(last, ":") {
				remote := last
				if i := strings.LastIndexByte(remote, '@'); i >= 0 {
					remote = remote[i+1:]
				}
				add(Publish, remote)
				if len(args) > 1 {
					out[len(out)-1].Source = args[len(args)-2]
				}
			}
		case "sendmail":
			add(Publish, "mail")
		case "curl":
			if has("--upload-file", "-T", "--form", "-F") {
				destination := ""
				for _, a := range args {
					if strings.HasPrefix(a, "https://") || strings.HasPrefix(a, "http://") {
						hostPath := strings.SplitN(a, "://", 2)[1]
						destination = strings.SplitN(hostPath, "/", 2)[0]
						if strings.ContainsAny(destination, "@?#") {
							destination = ""
						}
					}
				}
				add(Publish, destination)
				for i, a := range args {
					if a == "-T" || a == "--upload-file" {
						out[len(out)-1].Source = arg(i + 1)
					}
				}
			}
		default:
			if strings.HasPrefix(prog, "mkfs.") && !has("-N", "--help", "--version") {
				add(Erase, firstDevice)
			}
		}
	}
	if match := redirectDevice.FindStringSubmatch(OuterCommand(cmd)); match != nil && deviceOutput.MatchString(match[1]) {
		out = append(out, Effect{Kind: Erase, Host: host, Target: match[1]})
	}
	return out
}
