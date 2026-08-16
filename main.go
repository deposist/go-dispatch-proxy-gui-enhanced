//go:build !openwrt

package main

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	gonet "github.com/shirou/gopsutil/v4/net"
)

var proxy ProxyServer
var tunnel TunServer

// NICRow tracks one interface row in the GUI.
type NICRow struct {
	Name      string
	IP        string
	Check     *widget.Check
	Slider    *widget.Slider
	ValueLbl  *widget.Label
	HealthLbl *widget.Label

	// Widgets per statistics panel (reused across refreshes)
	StatsNameLbl *widget.Label
	UpLbl        *widget.Label
	DownLbl      *widget.Label
	Graph        *MiniGraph
	PrevSent     uint64
	PrevRecv     uint64
}

// appState bundles everything the GUI and its background goroutines share.
// The dispatcher reference feeds the per-NIC health display and is swapped
// atomically when a service starts or stops.
type appState struct {
	nicMutex sync.Mutex
	nicRows  map[string]*NICRow

	dispMu sync.RWMutex
	disp   *Dispatcher

	statsMu    sync.Mutex
	lastSample time.Time
}

func (a *appState) setActiveDispatcher(d *Dispatcher) {
	a.dispMu.Lock()
	a.disp = d
	a.dispMu.Unlock()
}

func (a *appState) activeDispatcher() *Dispatcher {
	a.dispMu.RLock()
	defer a.dispMu.RUnlock()
	return a.disp
}

func main() {
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("PANIC: %v\n", r)
		}
	}()

	a := app.NewWithID("com.dispatch.proxy")
	a.Settings().SetTheme(&MatrixTheme{})
	w := a.NewWindow("Go Dispatch Proxy - Unified")
	w.Resize(fyne.NewSize(1100, 700))

	state := &appState{nicRows: make(map[string]*NICRow), lastSample: time.Now()}

	// --- Left Panel Components ---
	hostEntry := widget.NewEntry()
	hostEntry.SetText("127.0.0.1")
	portEntry := widget.NewEntry()
	portEntry.SetText("8080")
	forwardCheck := widget.NewCheck("Forward Mode", nil)
	tunnelCheck := widget.NewCheck("Tunnel (system interface)", nil)
	upstreamEntry := widget.NewEntry()
	upstreamEntry.SetPlaceHolder("empty = direct; 127.0.0.1:1080 = VPN proxy (e.g. Karing)")
	vpnHostEntry := widget.NewEntry()
	vpnHostEntry.SetPlaceHolder("VPN server host(s), comma-separated (leave empty if none)")
	smartCheck := widget.NewCheck("Smart balancing (adaptive)", nil)
	// Quiet Mode: default on to reduce CPU/RAM load
	quietCheck := widget.NewCheck("Quiet Mode (hide DEBUG logs)", nil)
	quietCheck.Checked = true

	// Enable Logs: allows disabling logging completely
	enableLogCheck := widget.NewCheck("Enable Logs", nil)
	enableLogCheck.Checked = true

	nicContainer := container.NewVBox()
	statsContainer := container.NewVBox()

	// currentSelections snapshots the interface choices on the GUI thread.
	currentSelections := func() map[string]nicSelection {
		state.nicMutex.Lock()
		defer state.nicMutex.Unlock()
		out := make(map[string]nicSelection, len(state.nicRows))
		for ip, row := range state.nicRows {
			out[ip] = nicSelection{Checked: row.Check.Checked, Weight: int(row.Slider.Value)}
		}
		return out
	}

	// refreshNICs rebuilds the interface list from the OS. Disappeared
	// NICs (unplugged USB/Wi-Fi) leave the runtime map entirely; survivors
	// keep the user's checkbox and weight.
	refreshNICs := func() {
		saved := currentSelections()
		loadedNICs := getValidInterfaces()
		sort.Slice(loadedNICs, func(i, j int) bool { return loadedNICs[i].ip < loadedNICs[j].ip })
		merged := mergeNICSelections(saved, loadedNICs)

		state.nicMutex.Lock()
		defer state.nicMutex.Unlock()

		nicContainer.Objects = nil
		statsContainer.Objects = nil

		headerObj := container.NewGridWithColumns(4,
			widget.NewLabelWithStyle("Interface", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			widget.NewLabelWithStyle("Upload (Mb/s)", fyne.TextAlignTrailing, fyne.TextStyle{Bold: true}),
			widget.NewLabelWithStyle("Download (Mb/s)", fyne.TextAlignTrailing, fyne.TextStyle{Bold: true}),
			widget.NewLabelWithStyle("Activity", fyne.TextAlignCenter, fyne.TextStyle{Bold: true}),
		)
		statsContainer.Add(headerObj)

		newRows := make(map[string]*NICRow, len(loadedNICs))
		for _, nic := range loadedNICs {
			sel := merged[nic.ip]

			lbl := widget.NewLabel(fmt.Sprintf("%s (%s)", nic.ip, nic.name))
			chk := widget.NewCheck("", nil)
			chk.Checked = sel.Checked
			sl := widget.NewSlider(1, 4)
			sl.Step = 1
			sl.Value = float64(sel.Weight)
			if sel.Weight < 1 {
				sl.Value = 1
			}
			valLbl := widget.NewLabel(fmt.Sprintf("%d", int(sl.Value)))
			sl.OnChanged = func(v float64) { valLbl.SetText(fmt.Sprintf("%d", int(v))) }

			healthLbl := widget.NewLabel("")

			sName := widget.NewLabel(fmt.Sprintf("%s (%s)", nic.ip, nic.name))
			sName.Truncation = fyne.TextTruncateEllipsis
			sUp := widget.NewLabel("0.00")
			sUp.Alignment = fyne.TextAlignTrailing
			sDown := widget.NewLabel("0.00")
			sDown.Alignment = fyne.TextAlignTrailing
			gr := NewMiniGraph(theme.PrimaryColor())

			row := &NICRow{
				Name: nic.name, IP: nic.ip, Check: chk, Slider: sl, ValueLbl: valLbl,
				HealthLbl:    healthLbl,
				StatsNameLbl: sName, UpLbl: sUp, DownLbl: sDown, Graph: gr,
			}
			newRows[nic.ip] = row

			sliderContainer := container.NewHBox(widget.NewLabel("Weight:"), sl, valLbl)
			topRow := container.NewBorder(nil, nil, chk, sliderContainer, lbl)
			nicContainer.Add(container.NewVBox(topRow, healthLbl))

			statsRow := container.NewGridWithColumns(4,
				sName,
				sUp,
				sDown,
				container.NewPadded(gr),
			)
			statsContainer.Add(statsRow)
		}
		state.nicRows = newRows

		nicContainer.Refresh()
		statsContainer.Refresh()
	}

	refreshBtn := widget.NewButton("Refresh Interfaces", refreshNICs)

	// Status labels: Proxy and Tunnel have independent lifecycles.
	proxyStatusLabel := widget.NewLabel("Proxy: Stopped")
	proxyStatusLabel.TextStyle = fyne.TextStyle{Bold: true}
	tunnelStatusLabel := widget.NewLabel("Tunnel: Stopped")
	tunnelStatusLabel.TextStyle = fyne.TextStyle{Bold: true}
	startBtn := widget.NewButton("Start Proxy", nil)

	// --- Log Area ---
	logArea := widget.NewMultiLineEntry()
	logArea.TextStyle = fyne.TextStyle{Monospace: true}
	logArea.Wrapping = fyne.TextWrapBreak
	logArea.Disable()

	var logMutex sync.Mutex
	logBuffer := make([]string, 0, 100)
	const maxLogLines = 100

	logger := func(msg string) {
		if !enableLogCheck.Checked {
			return
		}

		logMutex.Lock()
		defer logMutex.Unlock()

		if quietCheck.Checked && strings.Contains(msg, "[DEBUG]") {
			return
		}

		if len(logBuffer) >= maxLogLines {
			logBuffer = logBuffer[1:]
		}
		logBuffer = append(logBuffer, msg)

		finalText := strings.Join(logBuffer, "\n")

		fyne.Do(func() {
			logArea.SetText(finalText)
			logArea.CursorRow = len(logBuffer) - 1
			logArea.Refresh()
		})
	}

	clearLogsBtn := widget.NewButton("Clear Logs", func() {
		logMutex.Lock()
		logBuffer = logBuffer[:0]
		logMutex.Unlock()

		fyne.Do(func() {
			logArea.SetText("")
		})
	})
	clearLogsBtn.Importance = widget.LowImportance

	// --- Service state machines ---
	var proxyState, tunnelState *serviceController

	// refreshControls renders button and labels from the controller states;
	// always called on the GUI thread (via fyne.Do from onChange).
	refreshControls := func() {
		ps, ts := proxyState.State(), tunnelState.State()
		busy := ps == ServiceStarting || ps == ServiceStopping ||
			ts == ServiceStarting || ts == ServiceStopping

		var label string
		switch {
		case ts == ServiceRunning || ts == ServiceStopping:
			label = "Stop Tunnel"
		case ps == ServiceRunning || ps == ServiceStopping:
			label = "Stop Proxy"
		default:
			label = "Start Proxy"
		}

		startBtn.SetText(label)
		proxyStatusLabel.SetText(proxyState.describe())
		tunnelStatusLabel.SetText(tunnelState.describe())
		if busy {
			startBtn.Disable()
		} else {
			startBtn.Enable()
		}
	}

	proxyState = newServiceController("Proxy", func(s ServiceState, err error) {
		fyne.Do(func() {
			refreshControls()
			if s == ServiceError && err != nil {
				dialog.ShowError(err, w)
			}
		})
	})
	tunnelState = newServiceController("Tunnel", func(s ServiceState, err error) {
		fyne.Do(func() {
			refreshControls()
			if s == ServiceError && err != nil {
				dialog.ShowError(err, w)
			}
		})
	})

	// --- Statistics loop ---
	// The ticker is only a scheduler; rates use the real elapsed time since
	// the previous sample and guard against counter resets (NIC reconnect
	// makes the new counter smaller than the old one).
	updateStats := func() {
		state.nicMutex.Lock()
		rows := make([]*NICRow, 0, len(state.nicRows))
		for _, row := range state.nicRows {
			rows = append(rows, row)
		}
		state.nicMutex.Unlock()

		counters, err := gonet.IOCounters(true)
		if err != nil {
			return
		}
		counterMap := make(map[string]gonet.IOCountersStat)
		for _, c := range counters {
			counterMap[c.Name] = c
		}

		state.statsMu.Lock()
		elapsed := time.Since(state.lastSample)
		state.lastSample = time.Now()
		state.statsMu.Unlock()

		health := map[string]HealthSnapshot{}
		if disp := state.activeDispatcher(); disp != nil {
			health = disp.HealthSnapshotByIP()
		}

		type guiUpdate struct {
			row      *NICRow
			up, down float64
			health   string
		}
		updates := make([]guiUpdate, 0, len(rows))
		for _, row := range rows {
			var upRate, downRate float64
			if stat, exists := counterMap[row.Name]; exists {
				upRate = rateMbps(row.PrevSent, stat.BytesSent, elapsed)
				downRate = rateMbps(row.PrevRecv, stat.BytesRecv, elapsed)
				row.PrevSent = stat.BytesSent
				row.PrevRecv = stat.BytesRecv
			} else {
				// NIC gone from the counters: reset the baseline so its
				// return does not produce a bogus spike.
				row.PrevSent = 0
				row.PrevRecv = 0
			}

			healthText := ""
			if snap, ok := health[row.IP]; ok {
				healthText = healthLabel(snap)
			}
			updates = append(updates, guiUpdate{row: row, up: upRate, down: downRate, health: healthText})
		}

		fyne.Do(func() {
			for _, u := range updates {
				u.row.UpLbl.SetText(fmt.Sprintf("%.2f", u.up))
				u.row.DownLbl.SetText(fmt.Sprintf("%.2f", u.down))
				u.row.Graph.AddValue(u.down + u.up)
				u.row.HealthLbl.SetText(u.health)

				ip := u.row.IP
				if u.row.Check.Checked {
					u.row.StatsNameLbl.TextStyle = fyne.TextStyle{Bold: true}
					u.row.StatsNameLbl.SetText(fmt.Sprintf("▶ %s", ip))
				} else {
					u.row.StatsNameLbl.TextStyle = fyne.TextStyle{Bold: false}
					u.row.StatsNameLbl.SetText(ip)
				}
			}
		})
	}

	stopStats := make(chan struct{})
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				updateStats()
			case <-stopStats:
				return
			}
		}
	}()

	// --- Start/Stop logic ---
	stopService := func() {
		// Tunnel first: it owns system routes and DNS.
		if tunnelState.BeginStop() {
			state.setActiveDispatcher(nil)
			go func() {
				tunnel.Stop()
				tunnelState.StopDone()
			}()
			return
		}
		if proxyState.BeginStop() {
			state.setActiveDispatcher(nil)
			go func() {
				proxy.Stop()
				proxyState.StopDone()
			}()
		}
	}

	startBtn.OnTapped = func() {
		// Stop path when something is running.
		if tunnelState.State() == ServiceRunning || proxyState.State() == ServiceRunning {
			stopService()
			return
		}
		if tunnelState.State() == ServiceStarting || proxyState.State() == ServiceStarting ||
			tunnelState.State() == ServiceStopping || proxyState.State() == ServiceStopping {
			return // transition in progress; button should be disabled anyway
		}

		selections := currentSelections()
		selected := selectedBackendsFromNICs(selections)
		if len(selected) == 0 {
			dialog.ShowInformation("Error", "Please select at least one interface", w)
			return
		}

		cfg := DefaultDispatchConfig()
		cfg.Smart = smartCheck.Checked

		if tunnelCheck.Checked {
			if !tunnelState.BeginStart() {
				return
			}
			logger("--- Starting Tunnel ---")
			tunnel.SetUpstream(upstreamEntry.Text)
			tunnel.ResolveAndExclude(vpnHostEntry.Text)
			go func() {
				if err := tunnel.StartWithConfig(selected, logger, &cfg); err != nil {
					logger(fmt.Sprintf("[ERROR] %v", err))
					tunnelState.StartFailed(err)
					return
				}
				tunnelState.StartSucceeded()
				state.setActiveDispatcher(tunnel.Dispatcher())
			}()
			return
		}

		port, err := strconv.Atoi(portEntry.Text)
		if err != nil {
			dialog.ShowError(fmt.Errorf("invalid port: %v", err), w)
			return
		}

		if !proxyState.BeginStart() {
			return
		}
		logger("--- Starting Proxy ---")
		go func() {
			if err := proxy.StartWithConfig(hostEntry.Text, port, forwardCheck.Checked, selected, logger, &cfg); err != nil {
				logger(fmt.Sprintf("[ERROR] %v", err))
				proxyState.StartFailed(err)
				return
			}
			proxyState.StartSucceeded()
			state.setActiveDispatcher(proxy.Dispatcher())
		}()
	}

	w.SetOnClosed(func() {
		close(stopStats)
		tunnel.Stop()
		proxy.Stop()
		tunnelState.Reset()
		proxyState.Reset()
	})

	// Init
	refreshNICs()
	refreshControls()

	// --- Main layout ---

	topSettings := container.NewVBox(
		widget.NewLabelWithStyle("Settings", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewForm(
			widget.NewFormItem("Host", hostEntry),
			widget.NewFormItem("Port", portEntry),
		),
		widget.NewLabel("Protocols: HTTP, SOCKS5 (incl. UDP), SOCKS4/SOCKS4a"),
		forwardCheck,
		tunnelCheck,
		smartCheck,
		quietCheck,
		enableLogCheck,
		widget.NewSeparator(),
		container.NewHBox(
			widget.NewLabelWithStyle("Interfaces", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			layout.NewSpacer(),
			refreshBtn,
		),
	)

	bottomControls := container.NewVBox(
		widget.NewSeparator(),
		proxyStatusLabel,
		tunnelStatusLabel,
		startBtn,
	)

	nicScroll := container.NewVScroll(nicContainer)
	nicScroll.SetMinSize(fyne.NewSize(280, 0))

	leftPanel := container.NewBorder(topSettings, bottomControls, nil, nil, nicScroll)

	logHeader := container.NewBorder(nil, nil,
		widget.NewLabelWithStyle("Logs", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		clearLogsBtn,
	)

	rightPanel := container.NewVSplit(
		container.NewBorder(logHeader, nil, nil, nil, logArea),
		container.NewBorder(
			widget.NewLabelWithStyle("Real-time Statistics", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			nil, nil, nil,
			container.NewVScroll(statsContainer),
		),
	)
	rightPanel.SetOffset(0.5)

	content := container.NewBorder(nil, nil, container.NewPadded(leftPanel), nil, rightPanel)
	w.SetContent(content)
	w.ShowAndRun()
}

func getValidInterfaces() []nicInfo {
	var res []nicInfo
	ifaces, err := net.Interfaces()
	if err != nil {
		return res
	}

	virtualPatterns := []string{
		"virtual", "vbox", "vmware", "vethernet", "veth",
		"docker", "vpn", "tap", "tun", "host-only",
	}

	for _, i := range ifaces {
		lowerName := strings.ToLower(i.Name)
		isVirtual := false
		for _, pattern := range virtualPatterns {
			if strings.Contains(lowerName, pattern) {
				isVirtual = true
				break
			}
		}
		if isVirtual {
			continue
		}

		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}

		addrs, err := i.Addrs()
		if err != nil {
			continue
		}

		for _, addr := range addrs {
			var ip string
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP.String()
			case *net.IPAddr:
				ip = v.IP.String()
			}

			if strings.Count(ip, ".") == 3 &&
				!strings.HasPrefix(ip, "127.") &&
				!strings.HasPrefix(ip, "169.254.") &&
				!strings.HasPrefix(ip, "192.168.56.") {
				res = append(res, nicInfo{ip, i.Name})
			}
		}
	}
	return res
}
