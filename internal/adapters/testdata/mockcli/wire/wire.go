package wire

import "encoding/json"

type Scenario struct {
	Record          string   `json:"record,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	SessionID       string   `json:"session_id,omitempty"`
	Progress        []string `json:"progress,omitempty"`
	DelayMs         int      `json:"delay_ms,omitempty"`
	Final           string   `json:"final,omitempty"`
	InputTokens     int64    `json:"input_tokens,omitempty"`
	CacheReadTokens int64    `json:"cache_read_tokens,omitempty"`
	OutputTokens    int64    `json:"output_tokens,omitempty"`
	CostUSD         float64  `json:"cost_usd,omitempty"`
	StderrNoise     string   `json:"stderr_noise,omitempty"`
	ErrorText       string   `json:"error_text,omitempty"`
}

func (s Scenario) JSON() string {
	b, _ := json.Marshal(s)
	return string(b)
}

type Invocation struct {
	Provider string            `json:"provider"`
	Args     []string          `json:"args"`
	Cwd      string            `json:"cwd"`
	Stdin    string            `json:"stdin"`
	Prompt   string            `json:"prompt"`
	Env      map[string]string `json:"env"`
}
