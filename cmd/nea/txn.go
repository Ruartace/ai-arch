package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type txnMeta struct {
	ID          string `json:"id"`
	TS          string `json:"ts"`
	Op          string `json:"op"`
	Path        string `json:"path"`
	PrevExisted bool   `json:"prev_existed"`
	PrevMode    uint32 `json:"prev_mode"`
}

func txnRoot() string { return filepath.Join(dataDir(), "txn") }

func appendTxnIndex(meta txnMeta) {
	os.MkdirAll(txnRoot(), 0o755)
	f, err := os.OpenFile(filepath.Join(txnRoot(), "index.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(meta)
	f.Write(append(b, '\n'))
}

func readTxnIndex() []txnMeta {
	var out []txnMeta
	f, err := os.Open(filepath.Join(txnRoot(), "index.jsonl"))
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m txnMeta
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.ID != "" {
			out = append(out, m)
		}
	}
	return out
}

func createTxnForWrite(abs string) (txnMeta, error) {
	now := time.Now()
	meta := txnMeta{ID: fmt.Sprintf("%d", now.UnixNano()), TS: now.Format(time.RFC3339), Op: "write", Path: abs}
	dir := filepath.Join(txnRoot(), meta.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return meta, err
	}
	st, err := os.Stat(abs)
	if err == nil {
		meta.PrevExisted = true
		meta.PrevMode = uint32(st.Mode().Perm())
		b, rerr := os.ReadFile(abs)
		if rerr != nil {
			return meta, rerr
		}
		if werr := os.WriteFile(filepath.Join(dir, "backup"), b, 0o600); werr != nil {
			return meta, werr
		}
	} else if !os.IsNotExist(err) {
		return meta, err
	}
	appendTxnIndex(meta)
	return meta, nil
}

func createTxnForTrash(abs string) (txnMeta, error) {
	now := time.Now()
	meta := txnMeta{ID: fmt.Sprintf("%d", now.UnixNano()), TS: now.Format(time.RFC3339), Op: "trash", Path: abs}
	dir := filepath.Join(txnRoot(), meta.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return meta, err
	}
	if err := os.Rename(abs, filepath.Join(dir, "trashfile")); err != nil {
		return meta, err
	}
	appendTxnIndex(meta)
	return meta, nil
}

func runUndo(args []string) {
	listOnly := false
	target := ""
	for _, a := range args {
		switch a {
		case "--list", "-l":
			listOnly = true
		default:
			if target == "" {
				target = a
			}
		}
	}
	entries := readTxnIndex()
	if listOnly {
		if len(entries) == 0 {
			fmt.Println("(还没有事务)")
			return
		}
		start := len(entries) - 10
		if start < 0 {
			start = 0
		}
		for _, e := range entries[start:] {
			state := "可撤销"
			if _, err := os.Stat(filepath.Join(txnRoot(), e.ID)); err != nil {
				state = "已撤销"
			}
			fmt.Printf("%s  %s  %-5s  %s  %s\n", e.ID, e.TS, e.Op, state, e.Path)
		}
		return
	}
	var pick *txnMeta
	if target != "" {
		for i := range entries {
			if entries[i].ID == target {
				pick = &entries[i]
				break
			}
		}
		if pick == nil {
			fmt.Println("没有该事务:", target)
			os.Exit(1)
		}
		if _, err := os.Stat(filepath.Join(txnRoot(), pick.ID)); err != nil {
			fmt.Println("该事务已被撤销或不存在")
			os.Exit(1)
		}
	} else {
		for i := len(entries) - 1; i >= 0; i-- {
			if _, err := os.Stat(filepath.Join(txnRoot(), entries[i].ID)); err == nil {
				pick = &entries[i]
				break
			}
		}
		if pick == nil {
			fmt.Println("没有可撤销的事务")
			return
		}
	}
	dir := filepath.Join(txnRoot(), pick.ID)
	switch pick.Op {
	case "write":
		if pick.PrevExisted {
			b, err := os.ReadFile(filepath.Join(dir, "backup"))
			if err != nil {
				fmt.Println("撤销失败：读不到备份:", err)
				os.Exit(1)
			}
			os.MkdirAll(filepath.Dir(pick.Path), 0o755)
			if err := os.WriteFile(pick.Path, b, os.FileMode(pick.PrevMode)); err != nil {
				fmt.Println("撤销失败:", err)
				os.Exit(1)
			}
			fmt.Printf("已撤销写入 txn=%s：%s 恢复为写入前内容\n", pick.ID, pick.Path)
		} else {
			if err := os.Remove(pick.Path); err != nil && !os.IsNotExist(err) {
				fmt.Println("撤销失败:", err)
				os.Exit(1)
			}
			fmt.Printf("已撤销写入 txn=%s：删除新建文件 %s\n", pick.ID, pick.Path)
		}
	case "trash":
		src := filepath.Join(dir, "trashfile")
		if err := os.Rename(src, pick.Path); err != nil {
			fmt.Println("撤销失败:", err)
			os.Exit(1)
		}
		fmt.Printf("已撤销删除 txn=%s：%s 已移回原位\n", pick.ID, pick.Path)
	}
	os.Rename(dir, dir+".undone")
}
