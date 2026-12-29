package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func doctorFileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func doctorHTTPGet(url string) (int, []byte, error) {
	c := &http.Client{Timeout: 3 * time.Second}
	r, err := c.Get(url)
	if err != nil {
		return 0, nil, err
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	return r.StatusCode, b, nil
}

func runDoctor(args []string) {
	fmt.Println("== nea doctor ==")
	fails := 0
	check := func(ok bool, name, detail, hint string) {
		mark := "✓"
		if !ok {
			mark = "✗"
			fails++
		}
		fmt.Printf("%s %-11s %s\n", mark, name, detail)
		if !ok && hint != "" {
			fmt.Println("    →", hint)
		}
	}

	for _, b := range []string{"llama-server", "nea", "nead", "ai-models", "nea-float"} {
		p := filepath.Join(home(), ".local", "bin", b)
		check(doctorFileExists(p), "bin", p, "跑 scripts/bootstrap.sh 补齐")
	}

	cfgPath := filepath.Join(configDir(), "nead.json")
	var cfg struct {
		Listen string `json:"listen"`
		Local  struct {
			LlamaServer string `json:"llama_server"`
			Model       string `json:"model"`
		} `json:"local"`
		Cloud struct {
			BaseURL string `json:"base_url"`
			Model   string `json:"model"`
		} `json:"cloud"`
	}
	cfgRaw, cfgErr := os.ReadFile(cfgPath)
	parsed := cfgErr == nil && json.Unmarshal(cfgRaw, &cfg) == nil
	check(parsed, "config", cfgPath, "JSON 解析失败：对照 config/nead.json.example 修一下")
	if parsed {
		mp := expandTilde(cfg.Local.Model)
		check(doctorFileExists(mp), "model", mp, "模型缺失：跑 bootstrap 下载，或 ai-models list/use")
	}

	check(doctorFileExists(filepath.Join(configDir(), "profile.md")), "profile",
		filepath.Join(configDir(), "profile.md"), "缺失：cp config/profile.md ~/.config/nea/profile.md")

	envRaw, _ := os.ReadFile(filepath.Join(configDir(), "env"))
	envStr := string(envRaw)
	keySet := strings.Contains(envStr, "NEA_CLOUD_KEY=") && !strings.Contains(envStr, "NEA_CLOUD_KEY=\n")
	if parsed && cfg.Cloud.BaseURL != "" {
		check(keySet, "cloud-env", "NEA_CLOUD_KEY 已写入 ~/.config/nea/env", "在 ~/.config/nea/env 写 NEA_CLOUD_KEY=...（chmod 600）后 systemctl --user restart nead")
	} else {
		fmt.Println("· cloud-env   (未配置云路由，跳过)")
	}

	if code, body, err := doctorHTTPGet("http://127.0.0.1:8787/healthz"); err != nil || code != 200 {
		check(false, "gateway", "127.0.0.1:8787 无响应", "systemctl --user start nead；或看 journalctl --user -u nead")
	} else {
		var h map[string]any
		json.Unmarshal(body, &h)
		check(true, "gateway", fmt.Sprintf("127.0.0.1:8787 ok（local_up=%v cloud_ready=%v）", h["local_up"], h["cloud_ready"]), "")
		if b, _ := h["cloud_base_set"].(bool); b {
			if k, _ := h["cloud_key_set"].(bool); !k {
				check(false, "cloud-key", "nead 进程没读到 NEA_CLOUD_KEY", "写入 ~/.config/nea/env 后 systemctl --user restart nead")
			}
		}
	}

	if code, _, err := doctorHTTPGet("http://127.0.0.1:18090/health"); err == nil && code == 200 {
		check(true, "embed", "127.0.0.1:18090 ok", "")
	} else {
		check(false, "embed", "127.0.0.1:18090 无响应", "systemctl --user start nea-embed（RAG 需要）")
	}

	if chunks, err := loadRagIndex(); err == nil && len(chunks) > 0 {
		check(true, "rag", fmt.Sprintf("索引 %d 块", len(chunks)), "")
	} else {
		check(false, "rag", "还没有 RAG 索引", "nea rag index")
	}

	roots := writeRoots()
	fmt.Printf("· %-11s 写入白名单：%s\n", "write-roots", strings.Join(roots, ", "))

	if fails == 0 {
		fmt.Println("全部通过。")
	} else {
		fmt.Printf("%d 项异常，按上面 → 提示处理。\n", fails)
	}
}
