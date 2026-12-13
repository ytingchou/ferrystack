package main

// 長時間操作（掃描/打包/裝船/還原/驗證）跑 goroutine，UI 輪詢進度，
// 可取消、可暫停，不凍結畫面。

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var errCancelled = errors.New("已取消")

type jobCtl struct {
	cancelled atomic.Bool
	paused    atomic.Bool
	job       *Job
}

func (c *jobCtl) check() error {
	for c.paused.Load() && !c.cancelled.Load() {
		c.job.setStatus("paused")
		time.Sleep(150 * time.Millisecond)
	}
	if c.cancelled.Load() {
		return errCancelled
	}
	c.job.setStatus("running")
	return nil
}

func (c *jobCtl) progress(frac float64, msg string) {
	c.job.mu.Lock()
	if frac >= 0 {
		if frac > 1 {
			frac = 1
		}
		c.job.Progress = frac
	}
	if msg != "" {
		c.job.Message = msg
	}
	c.job.mu.Unlock()
}

type Job struct {
	ID       string      `json:"id"`
	Kind     string      `json:"kind"`
	Status   string      `json:"status"` // running|paused|done|error|cancelled
	Progress float64     `json:"progress"`
	Message  string      `json:"message"`
	Result   interface{} `json:"result,omitempty"`
	Error    string      `json:"error,omitempty"`

	mu  sync.Mutex
	ctl *jobCtl
}

func (j *Job) setStatus(s string) {
	j.mu.Lock()
	if j.Status == "running" || j.Status == "paused" {
		j.Status = s
	}
	j.mu.Unlock()
}

func (j *Job) snapshot() map[string]interface{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]interface{}{
		"id": j.ID, "kind": j.Kind, "status": j.Status, "progress": j.Progress,
		"message": j.Message, "result": j.Result, "error": j.Error,
	}
}

type jobManager struct {
	mu   sync.Mutex
	jobs map[string]*Job
}

func newJobManager() *jobManager { return &jobManager{jobs: map[string]*Job{}} }

func (m *jobManager) start(kind string, fn func(ctl *jobCtl) (interface{}, error)) string {
	j := &Job{ID: newID("job"), Kind: kind, Status: "running", Message: "準備中…"}
	j.ctl = &jobCtl{job: j}
	m.mu.Lock()
	m.jobs[j.ID] = j
	m.mu.Unlock()
	go func() {
		result, err := fn(j.ctl)
		j.mu.Lock()
		defer j.mu.Unlock()
		switch {
		case err == errCancelled:
			j.Status = "cancelled"
			j.Message = "已取消。已完成的部分都保留著，重新執行會續跑。"
		case err != nil:
			j.Status = "error"
			j.Error = err.Error()
			j.Message = "出錯了"
		default:
			j.Status = "done"
			j.Progress = 1
			j.Result = result
			j.Message = "完成"
		}
	}()
	return j.ID
}

func (m *jobManager) get(id string) *Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id]
}
