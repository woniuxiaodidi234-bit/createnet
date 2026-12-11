package hub

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
	"github.com/woniuxiaodidi234-bit/nettest/internal/version"
)

// lineRoutes serve the line set-up of docs/07: a launcher script that
// installs nettest-probe and runs "nettest-probe line", the address a
// machine connects from, and the commands for the web UI.
func (h *Hub) lineRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /line.sh", h.serveLineScript)
	mux.HandleFunc("GET /ip", h.serveIP)
	mux.HandleFunc("GET /api/line", h.admin(handle(h.apiLine)))
}

// serveIP answers with the caller's address, so that landings and relays
// learn their public IP from the hub instead of a third party.
func (h *Hub) serveIP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintln(w, h.clientIP(r))
}

func (h *Hub) serveLineScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fail := "#!/bin/sh\necho '错误: 无法识别汇总端地址，请从汇总端界面复制命令' >&2\nexit 1\n"
	hub, err := cleanHubURL(h.requestHub(r))
	if err != nil {
		fmt.Fprint(w, fail)
		return
	}
	pin := ""
	if strings.HasPrefix(hub, "https://") {
		pin = h.pin
	}
	// hub is rebuilt from validated parts and pin is base64: both are
	// safe inside the script's single quotes.
	script, err := line.Launcher{Hub: hub, Pin: pin}.Script()
	if err != nil {
		fmt.Fprint(w, fail)
		return
	}
	io.WriteString(w, script)
}

type lineInfo struct {
	Hub      string   `json:"hub"`
	Pin      string   `json:"pin"`
	Landing  string   `json:"landing"`
	Relay    string   `json:"relay"`
	Gost     string   `json:"gost"` // the GOST menu (docs/07 section 12)
	Warnings []string `json:"warnings"`
	// Release is the GitHub repository whose release this hub is, and
	// ReleaseLanding and ReleaseRelay the commands with that release's
	// line.sh, which work without the hub. All "" for other builds.
	Release        string `json:"release"`
	ReleaseLanding string `json:"release_landing"`
	ReleaseRelay   string `json:"release_relay"`
	ReleaseGost    string `json:"release_gost"`
}

// apiLine returns the commands of the line set-up for the web UI.
func (h *Hub) apiLine(r *http.Request) (any, error) {
	hub := r.URL.Query().Get("hub")
	if hub == "" {
		hub = h.requestHub(r)
	}
	hub, err := cleanHubURL(hub)
	if err != nil {
		return nil, err
	}
	info := lineInfo{Hub: hub, Warnings: []string{}}
	if strings.HasPrefix(hub, "https://") {
		info.Pin = h.pin
	}
	info.Landing = line.OneLiner(hub+"/line.sh", info.Pin, "landing")
	info.Relay = line.OneLiner(hub+"/line.sh", info.Pin, "relay <线路码>")
	info.Gost = line.OneLiner(hub+"/line.sh", info.Pin, "gost")
	if version.Repo != "" {
		info.Release = "https://github.com/" + version.Repo
		info.ReleaseLanding = line.OneLiner(line.ReleaseURL(version.Repo), "", "landing")
		info.ReleaseRelay = line.OneLiner(line.ReleaseURL(version.Repo), "", "relay <线路码>")
		info.ReleaseGost = line.OneLiner(line.ReleaseURL(version.Repo), "", "gost")
	}
	var missing []string
	for _, f := range h.distFiles() {
		if f.OS == "linux" && f.Arch != "mipsle" && !f.Available {
			missing = append(missing, f.File)
		}
	}
	if len(missing) > 0 {
		info.Warnings = append(info.Warnings, "汇总端的 dist 目录缺少 "+strings.Join(missing, "、")+"；还没装探针的服务器会下载失败")
	}
	return info, nil
}
