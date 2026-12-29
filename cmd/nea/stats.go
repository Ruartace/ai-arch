package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type usageLine struct {
	TS               string `json:"ts"`
	Route            string `json:"route"`
	Model            string `json:"model"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
}

type statsCfg struct {
	CloudPriceInPer1M  float64 `json:"cloud_price_in_per_1m"`
	CloudPriceOutPer1M float64 `json:"cloud_price_out_per_1m"`
}

func runStats(args []string) {
	month := time.Now().Format("2006-01")
	for i := 0; i < len(args); i++ {
		if (args[i] == "--month" || args[i] == "-m") && i+1 < len(args) {
			month = args[i+1]
			i++
		}
	}
	f, err := os.Open(filepath.Join(dataDir(), "usage.jsonl"))
	if err != nil {
		fmt.Println("(还没有 usage 记录)")
		return
	}
	defer f.Close()
	type agg struct {
		calls, pt, ct int
	}
	byRoute := map[string]*agg{}
	today := time.Now().Format("2006-01-02")
	todayCalls, todayTokens := 0, 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var u usageLine
		if json.Unmarshal(sc.Bytes(), &u) != nil {
			continue
		}
		if strings.HasPrefix(u.TS, today) {
			todayCalls++
			todayTokens += u.PromptTokens + u.CompletionTokens
		}
		if !strings.HasPrefix(u.TS, month) {
			continue
		}
		a := byRoute[u.Route]
		if a == nil {
			a = &agg{}
			byRoute[u.Route] = a
		}
		a.calls++
		a.pt += u.PromptTokens
		a.ct += u.CompletionTokens
	}
	var scfg statsCfg
	if b, err := os.ReadFile(filepath.Join(configDir(), "agent.json")); err == nil {
		json.Unmarshal(b, &scfg)
	}
	fmt.Printf("== nea 用量 %s ==\n", month)
	totalCloud := 0
	for _, route := range []string{"local", "cloud"} {
		a := byRoute[route]
		if a == nil {
			fmt.Printf("%-5s : 0 次\n", route)
			continue
		}
		line := fmt.Sprintf("%-5s : %d 次   prompt %d / completion %d tokens", route, a.calls, a.pt, a.ct)
		if route == "cloud" {
			totalCloud = a.pt + a.ct
			if scfg.CloudPriceInPer1M > 0 || scfg.CloudPriceOutPer1M > 0 {
				cost := float64(a.pt)/1e6*scfg.CloudPriceInPer1M + float64(a.ct)/1e6*scfg.CloudPriceOutPer1M
				line += fmt.Sprintf("   ≈ %.4f 元", cost)
			}
		}
		fmt.Println(line)
	}
	limit := int64(5000000)
	if b, err := os.ReadFile(filepath.Join(configDir(), "nead.json")); err == nil {
		var raw struct {
			Budget struct {
				MonthlyCloudTokenLimit int64 `json:"monthly_cloud_token_limit"`
			} `json:"budget"`
		}
		if json.Unmarshal(b, &raw) == nil && raw.Budget.MonthlyCloudTokenLimit > 0 {
			limit = raw.Budget.MonthlyCloudTokenLimit
		}
	}
	fmt.Printf("云预算 : %d / %d tokens (%.2f%%)\n", totalCloud, limit, float64(totalCloud)*100/float64(limit))
	fmt.Printf("今日   : %d 次 / %d tokens\n", todayCalls, todayTokens)
	if scfg.CloudPriceInPer1M == 0 && scfg.CloudPriceOutPer1M == 0 {
		fmt.Println("(在 ~/.config/nea/agent.json 配 cloud_price_in_per_1m / cloud_price_out_per_1m 可显示估算费用)")
	}
}
