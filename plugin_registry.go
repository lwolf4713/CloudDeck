package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

type PluginPreset struct {
	Name  string     `json:"name"`
	Query IndexQuery `json:"query"`
}
type RecipePlugin struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Description string         `json:"description"`
	Enabled     bool           `json:"enabled"`
	Presets     []PluginPreset `json:"presets"`
}
type PluginRegistry struct {
	mu      sync.Mutex
	path    string
	plugins []RecipePlugin
	loadErr bool
}

var pluginIDPattern = regexp.MustCompile("^[a-z][a-z0-9.-]{1,59}$")

func newPluginRegistry(dir string) *PluginRegistry {
	p := &PluginRegistry{path: filepath.Join(dir, "plugins-v21.json"), plugins: []RecipePlugin{}}
	if b, e := os.ReadFile(p.path); e == nil {
		if json.Unmarshal(b, &p.plugins) != nil {
			p.loadErr = true
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		p.loadErr = true
	}
	return p
}
func validatePlugin(p RecipePlugin) error {
	if !pluginIDPattern.MatchString(p.ID) || len(p.Name) == 0 || len(p.Name) > 100 || len(p.Description) > 500 || len(p.Presets) < 1 || len(p.Presets) > 20 {
		return errors.New("Invalid plugin manifest")
	}
	if _, e := versionParts(p.Version); e != nil {
		return e
	}
	for _, r := range p.Presets {
		q := r.Query
		if strings.TrimSpace(r.Name) == "" || len(r.Name) > 100 || len(q.Query) > 512 || q.DriveID != "" || !oneOf(q.Category, "", "all", "image", "video", "audio", "doc", "archive", "other") || q.MinBytes < 0 || q.MaxBytes < 0 || (q.MaxBytes > 0 && q.MinBytes > q.MaxBytes) {
			return errors.New("Invalid search preset")
		}
	}
	return nil
}
func (p *PluginRegistry) handle(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loadErr {
		writeJSON(w, 503, map[string]string{"error": "Plugin registry unavailable"})
		return
	}
	if r.Method == "GET" {
		writeJSON(w, 200, p.plugins)
		return
	}
	var q struct {
		Action  string       `json:"action"`
		ID      string       `json:"id"`
		Enabled bool         `json:"enabled"`
		Plugin  RecipePlugin `json:"plugin"`
	}
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid manifest JSON"})
		return
	}
	next := append([]RecipePlugin{}, p.plugins...)
	index := -1
	for i, x := range next {
		if x.ID == q.ID || q.Action == "install" && x.ID == q.Plugin.ID {
			index = i
			break
		}
	}
	switch q.Action {
	case "install":
		if e := validatePlugin(q.Plugin); e != nil {
			autoHTTPError(w, e)
			return
		}
		q.Plugin.Enabled = false // Explicit activation after import.
		if index >= 0 {
			next[index] = q.Plugin
		} else if len(next) < 25 {
			next = append(next, q.Plugin)
		} else {
			writeJSON(w, 400, map[string]string{"error": "Plugin limit reached"})
			return
		}
	case "toggle":
		if index < 0 {
			http.Error(w, "Plugin not found", 404)
			return
		}
		next[index].Enabled = q.Enabled
	case "remove":
		if index < 0 {
			http.Error(w, "Plugin not found", 404)
			return
		}
		next = append(next[:index], next[index+1:]...)
	default:
		writeJSON(w, 400, map[string]string{"error": "Unknown plugin action"})
		return
	}
	if e := atomicWriteJSON(p.path, next, 0600); e != nil {
		autoHTTPError(w, e)
		return
	}
	p.plugins = next
	writeJSON(w, 200, next)
}
func (p *PluginRegistry) folders() []SavedFolder {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []SavedFolder{}
	if p.loadErr {
		return out
	}
	for _, plug := range p.plugins {
		if plug.Enabled {
			for _, r := range plug.Presets {
				q := r.Query
				q.Page = 1
				q.Limit = 50
				out = append(out, SavedFolder{Name: plug.Name + " / " + r.Name, Query: q})
			}
		}
	}
	return out
}
