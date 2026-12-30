package main

import (
	"math"
	"strconv"
)

type UsageStat struct {
	Requests         int     `json:"requests"`
	MeasuredMiB      int     `json:"measured_mib"`
	AvgPrompt        float64 `json:"avg_prompt"`
	AvgCompletion    float64 `json:"avg_completion"`
	AvgMessageTokens float64 `json:"avg_message_tokens"`
	MaxPrompt        int     `json:"max_prompt"`
	MaxCompletion    int     `json:"max_completion"`
	TokenSamples     int     `json:"token_samples"`
}

func float(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
func (d *DB) usageStats() (map[string]UsageStat, error) {
	rows, e := d.query(`SELECT model,COUNT(*) AS requests,MAX(peak_rss_mib) AS peak,AVG(NULLIF(prompt_tokens,0)) AS avg_prompt,AVG(NULLIF(completion_tokens,0)) AS avg_completion,MAX(prompt_tokens) AS max_prompt,MAX(completion_tokens) AS max_completion,
 SUM(CASE WHEN context_messages>0 AND prompt_tokens>0 THEN 1 ELSE 0 END) AS token_samples,
 CAST(SUM(CASE WHEN context_messages>0 AND prompt_tokens>0 THEN prompt_tokens+completion_tokens ELSE 0 END) AS REAL)/NULLIF(SUM(CASE WHEN context_messages>0 AND prompt_tokens>0 THEN context_messages+CASE WHEN completion_tokens>0 THEN 1 ELSE 0 END ELSE 0 END),0) AS avg_message
 FROM telemetry GROUP BY model`)
	out := map[string]UsageStat{}
	for _, r := range rows {
		out[r["model"]] = UsageStat{Requests: parseInt(r["requests"]), MeasuredMiB: parseInt(r["peak"]), AvgPrompt: float(r["avg_prompt"]), AvgCompletion: float(r["avg_completion"]), AvgMessageTokens: float(r["avg_message"]), MaxPrompt: parseInt(r["max_prompt"]), MaxCompletion: parseInt(r["max_completion"]), TokenSamples: parseInt(r["token_samples"])}
	}
	return out, e
}

type Recommendation struct {
	UsageStat
	EstimatedMinimumMiB       int    `json:"estimated_minimum_mib"`
	RecommendedMiB            int    `json:"recommended_mib"`
	RecommendedContext        int    `json:"recommended_context"`
	EstimatedAtRecommendation int    `json:"estimated_at_recommendation"`
	EstimatedMessages         int    `json:"estimated_messages"`
	SafeBudgetMiB             int    `json:"safe_budget_mib"`
	Feasible                  bool   `json:"feasible"`
	Reason                    string `json:"reason"`
}

func roundUp(n, unit int) int { return ((n + unit - 1) / unit) * unit }
func recommend(m Model, mp ModelPolicy, p Policy, u UsageStat, physical, freePct int) Recommendation {
	r := Recommendation{UsageStat: u}
	r.SafeBudgetMiB = min(p.TotalMiB, physical) + p.swapAllowance()
	// Availability is dynamic. Only use it to cap what could be activated right now in the UI;
	// recommend based on policy/physical budget, not a flapping free-memory sample.
	context := mp.Context
	if m.Kind == "chat" {
		_, _, r.EstimatedMinimumMiB = estimates(m, 1024)
		if u.TokenSamples > 0 || u.MaxPrompt > 0 {
			// Use actual historical lengths (peak prompt + peak completion, slack; also protect average).
			need := max(u.MaxPrompt+u.MaxCompletion+512, int(math.Ceil((u.AvgPrompt+u.AvgCompletion)*1.5))+512)
			context = max(2048, min(8192, roundUp(need, 1024)))
		} else if context < 1024 {
			context = 4096
		}
	} else {
		_, _, r.EstimatedMinimumMiB = estimates(m, 0)
		context = 0
	}
	measuredMargin := 0
	if u.MeasuredMiB > 0 {
		measuredMargin = roundUp(int(math.Ceil(float64(u.MeasuredMiB)*1.3))+512, 256)
	}
	for {
		_, _, est := estimates(m, context)
		r.EstimatedAtRecommendation = est
		r.RecommendedMiB = roundUp(max(est, measuredMargin), 256)
		if r.RecommendedMiB <= r.SafeBudgetMiB || context <= 1024 || m.Kind != "chat" {
			break
		}
		context -= 1024
	}
	r.RecommendedContext = context
	r.Feasible = r.RecommendedMiB <= r.SafeBudgetMiB
	if m.Kind == "chat" && u.AvgMessageTokens > 0 {
		r.EstimatedMessages = max(0, int(float64(max(0, context-512-64))/u.AvgMessageTokens))
	}
	if !r.Feasible {
		r.Reason = "Даже минимальный контекст не помещается в общий безопасный бюджет; выберите меньшую модель."
	} else if u.Requests == 0 {
		r.Reason = "Нет измерений: консервативная статическая оценка."
	} else if m.Kind == "chat" && u.TokenSamples == 0 {
		r.Reason = "RAM по измеренному пику с запасом и статической оценке; для числа сообщений нужны новые запросы."
	} else {
		r.Reason = "Максимум из статической оценки и измеренного пика RSS + 30% + 512 МиБ; контекст по наблюдаемой длине запросов. Это ориентир, не гарантия."
	}
	return r
}
