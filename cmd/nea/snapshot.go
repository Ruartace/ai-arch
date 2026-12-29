package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type snapEntry struct {
	Root string `json:"root"`
	Dir  string `json:"dir"`
}

type snapMeta struct {
	ID      string      `json:"id"`
	TS      string      `json:"ts"`
	Label   string      `json:"label,omitempty"`
	Files   int         `json:"files"`
	Bytes   int64       `json:"bytes"`
	Entries []snapEntry `json:"entries"`
}

func snapRoot() string { return filepath.Join(dataDir(), "snapshots") }

func sanitizeLabel(p string) string {
	s := strings.Trim(p, string(os.PathSeparator))
	s = strings.NewReplacer(string(os.PathSeparator), "_", ":", "_").Replace(s)
	if s == "" {
		s = "root"
	}
	return s
}

func copyFile(src, dst string, mode os.FileMode) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	os.MkdirAll(filepath.Dir(dst), 0o755)
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, err
	}
	os.Chmod(dst, mode)
	return n, nil
}

func copyTree(src, dst string) (files int, bytes int64, err error) {
	err = filepath.WalkDir(src, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return nil
		}
		target := filepath.Join(dst, rel)
		if rel == "." {
			return os.MkdirAll(target, 0o755)
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			if link, lerr := os.Readlink(p); lerr == nil {
				os.Symlink(link, target)
			}
			return nil
		default:
			n, cerr := copyFile(p, target, info.Mode().Perm())
			if cerr != nil {
				return nil
			}
			files++
			bytes += n
			return nil
		}
	})
	return files, bytes, err
}

func createSnapshot(label string) (*snapMeta, error) {
	base := time.Now().Format("20060102-150405")
	id := base
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(snapRoot(), id)); os.IsNotExist(err) {
			break
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
	dir := filepath.Join(snapRoot(), id)
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o755); err != nil {
		return nil, err
	}
	meta := &snapMeta{ID: id, TS: time.Now().Format(time.RFC3339), Label: label}
	for _, root := range writeRoots() {
		st, err := os.Stat(root)
		if err != nil || !st.IsDir() {
			continue
		}
		labelDir := sanitizeLabel(root)
		dst := filepath.Join(dir, "files", labelDir)
		f, b, _ := copyTree(root, dst)
		meta.Files += f
		meta.Bytes += b
		meta.Entries = append(meta.Entries, snapEntry{Root: root, Dir: labelDir})
	}
	mb, _ := json.MarshalIndent(meta, "", "  ")
	os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644)
	return meta, nil
}

func runSnapshot(args []string) {
	list := false
	label := ""
	for _, a := range args {
		switch a {
		case "--list", "-l":
			list = true
		default:
			if label == "" {
				label = a
			}
		}
	}
	if list {
		ents, err := os.ReadDir(snapRoot())
		if err != nil || len(ents) == 0 {
			fmt.Println("(还没有快照)")
			return
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			b, rerr := os.ReadFile(filepath.Join(snapRoot(), e.Name(), "manifest.json"))
			if rerr != nil {
				continue
			}
			var m snapMeta
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			lbl := ""
			if m.Label != "" {
				lbl = " [" + m.Label + "]"
			}
			fmt.Printf("%s  %s  %d 文件  %s%s\n", m.ID, m.TS, m.Files, humanBytes(uint64(m.Bytes)), lbl)
		}
		return
	}
	meta, err := createSnapshot(label)
	if err != nil {
		fmt.Println("快照失败:", err)
		os.Exit(1)
	}
	lbl := ""
	if meta.Label != "" {
		lbl = " [" + meta.Label + "]"
	}
	fmt.Printf("已创建快照 %s%s：%d 个文件，%s（%d 个目录根）\n", meta.ID, lbl, meta.Files, humanBytes(uint64(meta.Bytes)), len(meta.Entries))
}

func loadSnapMeta(id string) (*snapMeta, error) {
	b, err := os.ReadFile(filepath.Join(snapRoot(), id, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m snapMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func restoreTree(src, dst string) (restored int, removed int) {
	srcSet := map[string]bool{}
	filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return nil
		}
		if rel != "." {
			srcSet[rel] = true
		}
		target := filepath.Join(dst, rel)
		if rel == "." {
			os.MkdirAll(target, 0o755)
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		switch {
		case d.IsDir():
			os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			if link, lerr := os.Readlink(p); lerr == nil {
				os.RemoveAll(target)
				os.Symlink(link, target)
			}
		default:
			os.RemoveAll(target)
			if _, cerr := copyFile(p, target, info.Mode().Perm()); cerr == nil {
				restored++
			}
		}
		return nil
	})
	var extras []string
	filepath.WalkDir(dst, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(dst, p)
		if rerr != nil || rel == "." {
			return nil
		}
		if !srcSet[rel] {
			extras = append(extras, p)
			if d.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	for _, p := range extras {
		if os.RemoveAll(p) == nil {
			removed++
		}
	}
	return restored, removed
}

func runRollback(args []string) {
	yes := false
	noPre := false
	target := ""
	for _, a := range args {
		switch a {
		case "-y", "--yes":
			yes = true
		case "--no-pre":
			noPre = true
		default:
			if target == "" {
				target = a
			}
		}
	}
	if target == "" {
		fmt.Println("用法: nea rollback [-y] [--no-pre] <snapshot-id>   （nea snapshot --list 查看）")
		return
	}
	meta, err := loadSnapMeta(target)
	if err != nil {
		fmt.Println("找不到快照或读取 manifest 失败:", err)
		os.Exit(1)
	}
	if !yes {
		fmt.Printf("将把 %d 个目录根回滚到快照 %s（%s）：\n", len(meta.Entries), meta.ID, meta.TS)
		for _, e := range meta.Entries {
			fmt.Println("  -", e.Root)
		}
		if stdinIsTTY() {
			fmt.Print("确认回滚？[y/N] ")
			var ans string
			fmt.Scanln(&ans)
			ans = strings.ToLower(strings.TrimSpace(ans))
			if ans != "y" && ans != "yes" {
				fmt.Println("已取消")
				return
			}
		} else {
			fmt.Println("非交互模式需要加 -y 才会执行（已取消）")
			os.Exit(1)
		}
	}
	if !noPre {
		if pre, perr := createSnapshot("pre-rollback"); perr == nil {
			fmt.Printf("回滚前已自动快照：%s\n", pre.ID)
		}
	}
	totalR, totalD := 0, 0
	for _, e := range meta.Entries {
		src := filepath.Join(snapRoot(), meta.ID, "files", e.Dir)
		r, d := restoreTree(src, e.Root)
		totalR += r
		totalD += d
	}
	fmt.Printf("已回滚到快照 %s：恢复 %d 个文件，删除 %d 个多余项\n", meta.ID, totalR, totalD)
}
