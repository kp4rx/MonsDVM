package web

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"monsdvm/internal/wifi"
)

func (s *Server) registerPortalRoutes(mux *http.ServeMux) {
	// AP settings & manual control
	mux.Handle("GET /api/wifi/ap", s.withAuth(http.HandlerFunc(s.handleWiFiAPStatus)))
	mux.Handle("PUT /api/wifi/ap", s.withAuth(http.HandlerFunc(s.handleWiFiAPUpdate)))
	mux.Handle("POST /api/wifi/ap/start", s.withAuth(http.HandlerFunc(s.handleWiFiAPStart)))
	mux.Handle("POST /api/wifi/ap/stop", s.withAuth(http.HandlerFunc(s.handleWiFiAPStop)))

	// Standalone mobile-first Captive Portal setup page & endpoints
	mux.HandleFunc("GET /portal", s.handleCaptivePortalPage)
	mux.HandleFunc("GET /api/wifi/portal/info", s.handlePortalInfo)
	mux.HandleFunc("POST /api/wifi/portal/connect", s.handlePortalConnect)

	// OS Captive Portal detection endpoints (iOS/macOS, Android/Chrome, Windows, Firefox)
	for _, probe := range []string{
		"GET /hotspot-detect.html",
		"GET /library/test/success.html",
		"GET /generate_204",
		"GET /gen_204",
		"GET /connecttest.txt",
		"GET /ncsi.txt",
		"GET /canonical.html",
		"GET /success.txt",
		"GET /redirect",
	} {
		mux.HandleFunc(probe, s.handleCaptiveProbe)
	}
}

func (s *Server) wifiAPBackend(w http.ResponseWriter) (WiFiAPBackend, bool) {
	b, ok := s.backend.(WiFiAPBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "Wi-Fi Setup AP not enabled")
		return nil, false
	}
	return b, true
}

// captivePortalMiddleware intercepts foreign-host HTTP requests (e.g. captive.apple.com,
// connectivitycheck.gstatic.com, msftconnecttest.com) while Setup AP mode is active
// and redirects clients directly to http://<apIP>/portal.
func (s *Server) captivePortalMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := s.backend.(WiFiAPBackend); ok {
			st := b.WiFiAPStatus()
			if st.Active {
				host := r.Host
				if h, _, err := net.SplitHostPort(host); err == nil {
					host = h
				}
				path := r.URL.Path
				isLocalHost := host == "" || host == st.Config.IP || host == "localhost" || host == "127.0.0.1"
				isAllowedPath := path == "/portal" ||
					strings.HasPrefix(path, "/api/") ||
					strings.HasPrefix(path, "/static/")
				if !isLocalHost && !isAllowedPath {
					http.Redirect(w, r, st.PortalURL, http.StatusFound)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleCaptiveProbe(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.backend.(WiFiAPBackend); ok {
		st := b.WiFiAPStatus()
		if st.Active {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, st.PortalURL, http.StatusFound)
			return
		}
	}
	if strings.Contains(r.URL.Path, "204") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<HTML><HEAD><TITLE>Success</TITLE></HEAD><BODY>Success</BODY></HTML>"))
}

func (s *Server) handleWiFiAPStatus(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, b.WiFiAPStatus())
}

func (s *Server) handleWiFiAPUpdate(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	var cfg wifi.APConfig
	if err := decodeJSONBody(w, r, &cfg); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := b.WiFiAPUpdateConfig(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleWiFiAPStart(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	st := b.WiFiAPStatus()
	// Start AP asynchronously after 300ms so this HTTP response reaches the browser
	// before wlan0 switches from client Wi-Fi into SoftAP mode.
	go func() {
		time.Sleep(300 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = b.WiFiAPStart(ctx)
	}()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "starting",
		"ssid":       st.Config.SSID,
		"portal_url": st.PortalURL,
	})
}

func (s *Server) handleWiFiAPStop(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = b.WiFiAPStop(ctx)
	}()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "stopping",
	})
}

func (s *Server) handlePortalInfo(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	apSt := b.WiFiAPStatus()
	callsign := ""
	if cfg := s.backend.Config(); cfg != nil {
		callsign = cfg.General.Callsign
	}
	nets := b.WiFiPortalScan(r.Context())
	if nets == nil {
		nets = []wifi.ScanResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"callsign":  callsign,
		"ap_active": apSt.Active,
		"ap_ssid":   apSt.Config.SSID,
		"ap_ip":     apSt.Config.IP,
		"networks":  nets,
	})
}

func (s *Server) handlePortalConnect(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiAPBackend(w)
	if !ok {
		return
	}
	// While Setup AP mode is active, allow connecting without Basic Auth so a
	// stranded user can restore Wi-Fi connectivity from a phone captive sheet.
	// Outside AP mode, enforce normal Basic Auth protection.
	if !b.WiFiAPStatus().Active {
		var authed bool
		s.withAuth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			authed = true
		})).ServeHTTP(w, r)
		if !authed {
			return
		}
	}

	var req wifi.AddNetworkRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.WiFiPortalConnect(r.Context(), req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "connecting",
		"ssid":    req.SSID,
		"message": "Wi-Fi credentials saved. Exiting Setup AP and connecting to " + req.SSID + "...",
	})
}

func (s *Server) handleCaptivePortalPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(captivePortalHTML))
}

const captivePortalHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>MonsDVM Wi-Fi Setup</title>
<style>
  :root{color-scheme:dark;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif}
  *{box-sizing:border-box}
  body{margin:0;background:#0d1117;color:#e6edf3;padding:18px;display:flex;justify-content:center}
  .wrap{width:100%;max-width:440px}
  .card{background:#161b22;border:1px solid #30363d;border-radius:12px;padding:18px;margin-bottom:14px}
  h1{margin:0 0 4px;font-size:1.3rem}
  .sub{margin:0 0 12px;color:#8b949e;font-size:.88rem}
  label{display:block;font-size:.82rem;color:#8b949e;margin:10px 0 4px}
  input,select{width:100%;padding:10px 12px;border-radius:8px;border:1px solid #30363d;background:#0d1117;color:#e6edf3;font-size:1rem}
  button{width:100%;margin-top:14px;padding:12px;border:0;border-radius:8px;background:#238636;color:#fff;font-weight:700;font-size:1rem;cursor:pointer}
  button:disabled{opacity:.6;cursor:default}
  .net-list{display:flex;flex-direction:column;gap:6px;max-height:220px;overflow-y:auto;margin-top:8px}
  .net-btn{margin:0;padding:9px 12px;background:#0d1117;border:1px solid #30363d;text-align:left;font-weight:500;font-size:.92rem;display:flex;justify-content:space-between;align-items:center}
  .net-btn:hover{border-color:#58a6ff}
  .meta{color:#8b949e;font-size:.78rem}
  .msg{padding:10px 12px;border-radius:8px;margin-top:12px;font-size:.9rem;display:none}
  .msg.ok{display:block;background:#132a1d;border:1px solid #2ea043;color:#7ee787}
  .msg.err{display:block;background:#2d1417;border:1px solid #f85149;color:#ffa198}
  a{color:#58a6ff;text-decoration:none;font-size:.86rem}
</style>
</head>
<body>
<div class="wrap">
  <div class="card">
    <h1>MonsDVM Wi-Fi Setup</h1>
    <p class="sub" id="sub">Connect your hotspot to a Wi-Fi network.</p>
    <div id="scan-wrap">
      <div class="meta">Nearby Networks (tap to select):</div>
      <div class="net-list" id="net-list"><div class="meta">Loading…</div></div>
    </div>
  </div>
  <div class="card">
    <form id="portal-form">
      <label for="ssid">Wi-Fi Network Name (SSID)</label>
      <input id="ssid" name="ssid" required autocomplete="off" placeholder="Enter SSID">
      <label for="psk">Password (leave blank for open network)</label>
      <input id="psk" name="psk" type="password" autocomplete="off" placeholder="WPA/WPA2 password">
      <label for="country">Country Code</label>
      <input id="country" name="country" value="US" maxlength="2" style="text-transform:uppercase">
      <button type="submit" id="btn-connect">Save &amp; Connect to Wi-Fi</button>
      <div id="msg" class="msg"></div>
    </form>
  </div>
  <div style="text-align:center"><a href="/dashboard">Open Full MonsDVM Dashboard →</a></div>
</div>
<script>
(async function(){
  const list = document.getElementById("net-list");
  const ssidEl = document.getElementById("ssid");
  const msgEl = document.getElementById("msg");
  try {
    const r = await fetch("/api/wifi/portal/info");
    const d = await r.json();
    if (d.callsign) document.getElementById("sub").textContent = d.callsign + " · Connect your hotspot to a Wi-Fi network.";
    list.innerHTML = "";
    if (!d.networks || d.networks.length === 0) {
      list.innerHTML = '<div class="meta">No cached scan results — enter SSID below.</div>';
    } else {
      for (const n of d.networks) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "net-btn";
        const s1 = document.createElement("span");
        s1.textContent = n.ssid;
        const s2 = document.createElement("span");
        s2.className = "meta";
        s2.textContent = (n.security || "WPA2") + " · " + (n.signal_percent || 0) + "%";
        b.append(s1, s2);
        b.onclick = () => { ssidEl.value = n.ssid; document.getElementById("psk").focus(); };
        list.appendChild(b);
      }
    }
  } catch (e) {
    list.innerHTML = '<div class="meta">Enter your Wi-Fi network below.</div>';
  }

  document.getElementById("portal-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = document.getElementById("btn-connect");
    btn.disabled = true;
    msgEl.className = "msg";
    msgEl.textContent = "";
    try {
      const resp = await fetch("/api/wifi/portal/connect", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({
          ssid: ssidEl.value.trim(),
          psk: document.getElementById("psk").value,
          country: document.getElementById("country").value.trim().toUpperCase(),
          priority: 10
        })
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || ("HTTP " + resp.status));
      msgEl.className = "msg ok";
      msgEl.textContent = data.message || "Saved! Connecting to Wi-Fi...";
    } catch (err) {
      msgEl.className = "msg err";
      msgEl.textContent = "Error: " + err.message;
      btn.disabled = false;
    }
  });
})();
</script>
</body>
</html>
`
