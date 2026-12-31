package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

type StoredMessage struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Content    string          `json:"content"`
	Annotation string          `json:"annotation"`
	Created    int64           `json:"created"`
	Active     *bool           `json:"active,omitempty"`
	Excluded   bool            `json:"excluded,omitempty"`
	Metrics    json.RawMessage `json:"metrics,omitempty"`
}
type StoredChat struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Model    string          `json:"model"`
	Updated  int64           `json:"updated"`
	Messages []StoredMessage `json:"messages,omitempty"`
}

func openStore(dir string) (*DB, error) {
	d, err := openSQLiteHandle(dir)
	if err != nil {
		return nil, err
	}
	e := d.exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;
 CREATE TABLE IF NOT EXISTS chats(id TEXT PRIMARY KEY,title TEXT NOT NULL,model TEXT NOT NULL,updated INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS messages(id TEXT PRIMARY KEY,chatid TEXT NOT NULL REFERENCES chats(id) ON DELETE CASCADE,position INTEGER NOT NULL,role TEXT NOT NULL,content TEXT NOT NULL,annotation TEXT NOT NULL,created INTEGER NOT NULL,active INTEGER NOT NULL,metrics TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS msgs_chat ON messages(chatid,position);
 CREATE VIRTUAL TABLE IF NOT EXISTS annotations USING fts5(chatid UNINDEXED,msgid UNINDEXED,annotation,tokenize='unicode61');
 CREATE TABLE IF NOT EXISTS web_knowledge(id TEXT PRIMARY KEY,url TEXT NOT NULL,title TEXT NOT NULL,excerpt TEXT NOT NULL,retrieved TEXT NOT NULL,search_text TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY,v TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS telemetry(ts INTEGER NOT NULL,model TEXT NOT NULL,prompt_tokens INTEGER NOT NULL,completion_tokens INTEGER NOT NULL,ttft_ms INTEGER NOT NULL,total_ms INTEGER NOT NULL,peak_rss_mib INTEGER NOT NULL,estimated_mib INTEGER NOT NULL,trimmed INTEGER NOT NULL);
 `)
	if e != nil {
		return nil, e
	}
	// Additive migrations preserve existing data. Legacy inactive messages are treated
	// conservatively as excluded because v0.2.0 did not store their reason.
	cols, e := d.query("PRAGMA table_info(messages)")
	if e != nil {
		return nil, e
	}
	hasExcluded := false
	for _, c := range cols {
		if c["name"] == "excluded" {
			hasExcluded = true
		}
	}
	if !hasExcluded {
		if e = d.exec("BEGIN IMMEDIATE; ALTER TABLE messages ADD COLUMN excluded INTEGER NOT NULL DEFAULT 0; UPDATE messages SET excluded=1 WHERE active=0; COMMIT;"); e != nil {
			return nil, e
		}
	}
	cols, e = d.query("PRAGMA table_info(telemetry)")
	if e != nil {
		return nil, e
	}
	hasCount := false
	for _, c := range cols {
		if c["name"] == "context_messages" {
			hasCount = true
		}
	}
	if !hasCount {
		if e = d.exec("ALTER TABLE telemetry ADD COLUMN context_messages INTEGER NOT NULL DEFAULT 0"); e != nil {
			return nil, e
		}
	}
	rows, e := d.query("SELECT v FROM meta WHERE k='legacy_migrated'")
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		legacy, e := os.ReadFile(filepath.Join(dir, "history.json"))
		var old []StoredChat
		if e == nil && json.Unmarshal(legacy, &old) != nil {
			return nil, fmt.Errorf("Не удалось мигрировать history.json; оригинал сохранён")
		}
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		if e = d.exec("BEGIN IMMEDIATE"); e != nil {
			return nil, e
		}
		good := false
		defer func() {
			if !good {
				d.exec("ROLLBACK")
			}
		}()
		for _, c := range old {
			for i := range c.Messages {
				if c.Messages[i].Active != nil && !*c.Messages[i].Active {
					c.Messages[i].Excluded = true
				}
			}
			if e = d.save(c, false); e != nil {
				return nil, e
			}
		}
		if _, e = d.query("INSERT INTO meta(k,v) VALUES('legacy_migrated','yes')"); e != nil {
			return nil, e
		}
		if e = d.exec("COMMIT"); e != nil {
			return nil, e
		}
		good = true
	}
	return d, nil
}
func brief(s string) string {
	// Extractive local annotation only: no LLM, no full-content indexing.
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= 160 {
		return s
	}
	return string(r[:157]) + "…"
}
func (d *DB) save(c StoredChat, tx bool) (err error) {
	if tx {
		if err = d.exec("BEGIN IMMEDIATE"); err != nil {
			return
		}
		defer func() {
			if err != nil {
				d.exec("ROLLBACK")
			} else {
				err = d.exec("COMMIT")
				if err != nil {
					d.exec("ROLLBACK")
				}
			}
		}()
	}
	if c.ID == "" || len(c.ID) > 128 || len(c.Messages) > 1500 {
		return fmt.Errorf("invalid chat")
	}
	if c.Updated == 0 {
		c.Updated = time.Now().Unix()
	}
	if _, err = d.query("INSERT INTO chats VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET title=excluded.title,model=excluded.model,updated=excluded.updated", c.ID, c.Title, c.Model, c.Updated); err != nil {
		return
	}
	for i, m := range c.Messages {
		if m.ID == "" {
			m.ID = fmt.Sprintf("%s:%d", c.ID, i)
		}
		if m.Created == 0 {
			m.Created = c.Updated
		}
		if m.Annotation == "" {
			m.Annotation = brief(m.Content)
		}
		active := 1
		if m.Active != nil && !*m.Active {
			active = 0
		}
		if m.Role != "user" && m.Role != "assistant" && m.Role != "system" {
			return fmt.Errorf("invalid role")
		}
		excluded := 0
		if m.Excluded {
			excluded = 1
			active = 0
		}
		if _, err = d.query("INSERT INTO messages(id,chatid,position,role,content,annotation,created,active,metrics,excluded) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET position=excluded.position,content=excluded.content,annotation=excluded.annotation,active=excluded.active,metrics=excluded.metrics,excluded=excluded.excluded WHERE chatid=excluded.chatid", m.ID, c.ID, i, m.Role, m.Content, m.Annotation, m.Created, active, string(m.Metrics), excluded); err != nil {
			return
		}
		if rows, e := d.query("SELECT changes() AS n"); e != nil || len(rows) != 1 || rows[0]["n"] != "1" {
			return fmt.Errorf("message ID belongs to another chat")
		}
		if _, err = d.query("DELETE FROM annotations WHERE msgid=?", m.ID); err != nil {
			return
		}
		if _, err = d.query("INSERT INTO annotations VALUES(?,?,?)", c.ID, m.ID, m.Annotation); err != nil {
			return
		}
	}
	return
}
func (d *DB) resetIdle(hours int) error {
	_, e := d.query("UPDATE messages SET active=0 WHERE active=1 AND chatid IN (SELECT id FROM chats WHERE updated<?)", time.Now().Unix()-int64(hours*3600))
	return e
}
func (d *DB) list(q string) ([]map[string]string, error) {
	if strings.TrimSpace(q) == "" {
		return d.query("SELECT id,title,model,updated FROM chats ORDER BY updated DESC LIMIT 500")
	}
	words := strings.FieldsFunc(q, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) == 0 {
		return []map[string]string{}, nil
	}
	if len(words) > 10 {
		words = words[:10]
	}
	for i := range words {
		words[i] = "\"" + words[i] + "\"*"
	}
	return d.query("SELECT DISTINCT chats.id,title,model,updated FROM annotations JOIN chats ON annotations.chatid=chats.id WHERE annotations MATCH ? ORDER BY updated DESC LIMIT 200", strings.Join(words, " AND "))
}
func (d *DB) detail(id string) (map[string]any, error) {
	c, e := d.query("SELECT id,title,model,updated FROM chats WHERE id=?", id)
	if e != nil || len(c) == 0 {
		return nil, fmt.Errorf("dialog not found")
	}
	rows, e := d.query("SELECT id,role,content,annotation,created,active,metrics,excluded FROM messages WHERE chatid=? ORDER BY position", id)
	if e != nil {
		return nil, e
	}
	ms := []map[string]any{}
	for _, r := range rows {
		m := map[string]any{}
		for k, v := range r {
			m[k] = v
		}
		m["active"] = r["active"] == "1"
		m["excluded"] = r["excluded"] == "1"
		var metrics any
		if json.Unmarshal([]byte(r["metrics"]), &metrics) == nil {
			m["metrics"] = metrics
		} else {
			delete(m, "metrics")
		}
		ms = append(ms, m)
	}
	return map[string]any{"id": c[0]["id"], "title": c[0]["title"], "model": c[0]["model"], "updated": c[0]["updated"], "messages": ms}, nil
}
