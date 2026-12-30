package observer

import (
	"embed"
	"net/http"
	"path"
)

// DashboardIcon is also used by the installed native plugin bundle.
//
//go:embed dashboard/icon.svg
var DashboardIcon string

// The shell contains no account data, credentials or external dependencies.
//
//go:embed dashboard/*
var dashboardFiles embed.FS

func serveDashboardAsset(w http.ResponseWriter, name string) {
	data, err := dashboardFiles.ReadFile("dashboard/" + name)
	if err != nil {
		http.Error(w, "dashboard unavailable", http.StatusNotFound)
		return
	}
	switch path.Ext(name) {
	case ".html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case ".js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	}
	_, _ = w.Write(data)
}
