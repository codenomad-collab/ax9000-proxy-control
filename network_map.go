package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const networkMapInterval = 15 * time.Second

type NetworkMapNode struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Model          string   `json:"model,omitempty"`
	IP             string   `json:"ip,omitempty"`
	MAC            string   `json:"mac,omitempty"`
	Role           string   `json:"role"`
	State          string   `json:"state"`
	ParentID       string   `json:"parent_id,omitempty"`
	Backhaul       string   `json:"backhaul"`
	Quality        string   `json:"quality"`
	Interface      string   `json:"interface,omitempty"`
	Port           string   `json:"port,omitempty"`
	SpeedMbps      int      `json:"speed_mbps,omitempty"`
	Duplex         string   `json:"duplex,omitempty"`
	SignalDBM      *int     `json:"signal_dbm,omitempty"`
	TXPhyMbps      float64  `json:"tx_phy_mbps,omitempty"`
	RXPhyMbps      float64  `json:"rx_phy_mbps,omitempty"`
	Channel        int      `json:"channel,omitempty"`
	OnlineDevices  int      `json:"online_devices"`
	StationAliases []string `json:"-"`
}

type NetworkMapDevice struct {
	MAC          string   `json:"mac"`
	Name         string   `json:"name"`
	IPs          []string `json:"ips"`
	KnownIPs     []string `json:"known_ips"`
	State        string   `json:"state"`
	NodeID       string   `json:"node_id,omitempty"`
	NodeName     string   `json:"node_name,omitempty"`
	ParentMAC    string   `json:"parent_mac,omitempty"`
	Connection   string   `json:"connection"`
	Interface    string   `json:"interface,omitempty"`
	Band         string   `json:"band,omitempty"`
	Channel      int      `json:"channel,omitempty"`
	SignalDBM    *int     `json:"signal_dbm,omitempty"`
	TXPhyMbps    float64  `json:"tx_phy_mbps,omitempty"`
	RXPhyMbps    float64  `json:"rx_phy_mbps,omitempty"`
	Protocol     string   `json:"protocol,omitempty"`
	Port         string   `json:"port,omitempty"`
	SpeedMbps    int      `json:"speed_mbps,omitempty"`
	Duplex       string   `json:"duplex,omitempty"`
	Source       string   `json:"source"`
	LocationNote string   `json:"location_note,omitempty"`
}

type NetworkMap struct {
	Nodes    []NetworkMapNode   `json:"nodes"`
	Devices  []NetworkMapDevice `json:"devices"`
	Warnings []string           `json:"warnings"`
}

type NetworkMapMove struct {
	MAC  string    `json:"mac"`
	Name string    `json:"name"`
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

type NetworkMapResponse struct {
	Available   bool             `json:"available"`
	Running     bool             `json:"running"`
	Message     string           `json:"message"`
	CollectedAt time.Time        `json:"collected_at,omitempty"`
	AgeSeconds  int              `json:"age_seconds"`
	Data        *NetworkMap      `json:"data,omitempty"`
	Moves       []NetworkMapMove `json:"moves"`
}

// Read-only, demand-driven sampling. No disk history, device scans or changes to
// wireless configuration. Closed browsers do not keep this sampler running.
type networkMapMonitor struct {
	mu          sync.Mutex
	collect     func(context.Context) (*NetworkMap, error)
	lastAttempt time.Time
	result      NetworkMapResponse
	locations   map[string]NetworkMapDevice
}

func newNetworkMapMonitor(c *networkMapCollector) *networkMapMonitor {
	return &networkMapMonitor{collect: c.Collect, locations: map[string]NetworkMapDevice{}, result: NetworkMapResponse{Message: "尚未采集", Moves: []NetworkMapMove{}}}
}

func (m *networkMapMonitor) snapshot() NetworkMapResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if !m.result.Running && (m.lastAttempt.IsZero() || now.Sub(m.lastAttempt) >= networkMapInterval) {
		m.lastAttempt = now
		m.result.Running = true
		go m.sample()
	}
	r := m.result
	r.Moves = append([]NetworkMapMove{}, r.Moves...)
	if !r.CollectedAt.IsZero() {
		r.AgeSeconds = max(0, int(now.Sub(r.CollectedAt).Seconds()))
		if r.AgeSeconds > 45 {
			r.Available = false
		}
	}
	return r
}

func (m *networkMapMonitor) sample() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var data *NetworkMap
	var err error
	func() {
		defer func() {
			if recover() != nil {
				err = errors.New("network collector panic isolated")
			}
		}()
		data, err = m.collect(ctx)
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.result.Running = false
	if err != nil || ctx.Err() != nil {
		m.result.Available = false
		m.result.Message = "采集失败，已有内容仅为旧快照"
		if errors.Is(err, os.ErrNotExist) {
			m.result.Message = "固件未提供设备采集接口"
		}
		return
	}
	if data == nil {
		m.result.Available = false
		m.result.Message = "设备接口未返回有效快照"
		return
	}
	now := time.Now()
	for _, d := range data.Devices {
		previous, found := m.locations[d.MAC]
		if found && previous.State == "online" && d.State == "online" && previous.NodeID != "" && d.NodeID != "" && (previous.NodeID != d.NodeID || previous.Interface != d.Interface) {
			move := NetworkMapMove{MAC: d.MAC, Name: d.Name, From: locationSummary(previous), To: locationSummary(d), At: now}
			m.result.Moves = append([]NetworkMapMove{move}, m.result.Moves...)
			if len(m.result.Moves) > 64 {
				m.result.Moves = m.result.Moves[:64]
			}
		}
	}
	// Replace, rather than accumulate every MAC ever seen. Input is capped at 512.
	m.locations = make(map[string]NetworkMapDevice, len(data.Devices))
	for _, d := range data.Devices {
		m.locations[d.MAC] = d
	}
	m.result.Data, m.result.Available, m.result.CollectedAt = data, true, now
	m.result.Message = "只读快照，每15秒按需更新"
}

func locationSummary(d NetworkMapDevice) string {
	return strings.TrimSpace(d.NodeName + " · " + d.Interface)
}

func (a *App) handleNetworkMap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "只支持 GET")
		return
	}
	writeJSON(w, http.StatusOK, a.networkMap.snapshot())
}

type trafficDevice struct {
	HW          string          `json:"hw"`
	Parent      string          `json:"parent"`
	Hostname    string          `json:"hostname"`
	Interface   string          `json:"ifname"`
	IsAP        int             `json:"is_ap"`
	Assoc       *int            `json:"assoc"`
	Age         *int            `json:"ageing_timer"`
	RouterAge   *int            `json:"router_info_ageing"`
	WirelessAge *int            `json:"wireless_ageing"`
	Description string          `json:"description"`
	Port        string          `json:"port"`
	PortSpeed   string          `json:"portspeed"`
	Signal      json.RawMessage `json:"signal"`
	TXRate      json.RawMessage `json:"nego_tx_rate"`
	RXRate      json.RawMessage `json:"nego_rx_rate"`
	Protocol    string          `json:"wifiprotocol"`
	IPs         []trafficIP     `json:"ip_list"`
}

type trafficIP struct {
	IP  string `json:"ip"`
	Age int    `json:"ageing_timer"`
}

type stationReading struct {
	MAC, Interface string
	Channel        int
	Signal         *int
	TX, RX         float64
}

type networkMapCollector struct {
	cfg        Config
	resolver   *meshNodesResolver
	ubus       string
	wlanconfig string
	sysNet     string
	leasesPath string
	run        func(context.Context, string, ...string) ([]byte, error)
}

func newNetworkMapCollector(cfg Config, resolver *meshNodesResolver) *networkMapCollector {
	return &networkMapCollector{cfg: cfg, resolver: resolver, ubus: "/bin/ubus", wlanconfig: "/usr/sbin/wlanconfig", sysNet: "/sys/class/net", leasesPath: "/tmp/dhcp.leases", run: boundedNetworkCommand}
}

type networkOutput struct{ bytes.Buffer }

func (b *networkOutput) Write(p []byte) (int, error) {
	if len(p) > (2<<20)-b.Len() {
		return 0, errors.New("network command output exceeds 2 MiB")
	}
	return b.Buffer.Write(p)
}

func boundedNetworkCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout networkOutput
	cmd.Stdout = &stdout
	err := cmd.Run()
	return stdout.Bytes(), err
}

func (c *networkMapCollector) Collect(ctx context.Context) (*NetworkMap, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	b, err := c.run(queryCtx, c.ubus, "-t", "3", "call", "trafficd", "hw", `{"detail":true,"wlan":true,"port":true}`)
	cancel()
	if err != nil {
		return nil, err
	}
	var records map[string]trafficDevice
	if err := json.Unmarshal(b, &records); err != nil || records == nil || len(records) > 512 {
		return nil, errors.New("invalid or excessive trafficd device records")
	}
	stations := map[string]stationReading{}
	warnings := []string{}
	interfaces, err := os.ReadDir(c.sysNet)
	if err != nil {
		warnings = append(warnings, "本机无线接口不可读，设备归属仅使用固件上报")
	}
	queried := 0
	for _, entry := range interfaces {
		if !safeStationInterface(entry.Name()) || queried >= 8 {
			continue
		}
		queried++
		stationCtx, stop := context.WithTimeout(ctx, 700*time.Millisecond)
		out, e := c.run(stationCtx, c.wlanconfig, entry.Name(), "list", "sta")
		stop()
		if e != nil {
			warnings = append(warnings, entry.Name()+" 实时关联不可读；不把历史无线缓存当成当前信号")
			continue
		}
		for mac, sta := range parseStationReadings(string(out), entry.Name()) {
			stations[mac] = sta
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := c.cfg.MeshNodesPath
	if c.resolver != nil {
		path = c.resolver.Resolve()
	}
	mesh := readMeshStats(c.cfg.MeshConfigPath, path, time.Now())
	leases, _ := readLimitedFile(c.leasesPath, 256<<10)
	aliases := readMeshStationAliases(path)
	localMAC := normalizeDeviceMAC(strings.TrimSpace(readSmallFile(filepath.Join(c.sysNet, "br-lan", "address"))))
	data := buildNetworkMap(records, stations, mesh, aliases, parseDeviceLeases(string(leases)), c.cfg.Listen, localMAC)
	data.Warnings = append(data.Warnings, warnings...)
	for i := range data.Nodes {
		n := &data.Nodes[i]
		if n.Backhaul == "ethernet" && n.ParentID == "local" && n.State == "online" {
			n.SpeedMbps, n.Duplex = readMapLink(c.sysNet, n.Interface)
		}
	}
	for i := range data.Devices {
		d := &data.Devices[i]
		if d.Connection == "ethernet" && d.NodeID == "local" && d.State == "online" {
			d.SpeedMbps, d.Duplex = readMapLink(c.sysNet, d.Interface)
		}
	}
	return data, nil
}

func safeStationInterface(s string) bool {
	if !(strings.HasPrefix(s, "wl") || strings.HasPrefix(s, "ath")) || len(s) > 15 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func normalizeDeviceMAC(s string) string {
	m, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(m) != 6 || m[0]&1 != 0 || bytes.Equal(m, make([]byte, 6)) {
		return ""
	}
	return strings.ToLower(m.String())
}

func mapDeviceState(r trafficDevice) string {
	if r.Assoc == nil {
		return "unknown"
	}
	if *r.Assoc == 0 {
		return "offline"
	}
	if *r.Assoc == 1 && r.Age != nil && *r.Age >= 0 && *r.Age <= 120 {
		return "online"
	}
	return "unknown"
}

func parseStationReadings(s, iface string) map[string]stationReading {
	out := map[string]stationReading{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		mac := normalizeDeviceMAC(f[0])
		channel, e := strconv.Atoi(f[2])
		signal, e2 := strconv.Atoi(f[5])
		if mac == "" || e != nil || e2 != nil || channel <= 0 || channel > 233 || signal > -1 || signal < -127 {
			continue
		}
		out[mac] = stationReading{MAC: mac, Interface: iface, Channel: channel, Signal: &signal, TX: parseMapRate(f[3]), RX: parseMapRate(f[4])}
	}
	return out
}

func parseMapRate(s string) float64 {
	s = strings.TrimSpace(s)
	for _, suffix := range []string{"Mbps", "Mbit/s", "M"} {
		s = strings.TrimSuffix(s, suffix)
	}
	v, e := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100000 {
		return 0
	}
	return v
}

func mapRawRate(r json.RawMessage) float64 {
	return parseMapRate(strings.Trim(string(r), `"`))
}

func mapRawSignal(r json.RawMessage) *int {
	v, e := strconv.Atoi(strings.Trim(string(r), `"`))
	if e != nil || v < -127 || v >= 0 {
		return nil
	}
	return &v
}

func readMapLink(root, iface string) (int, string) {
	// Interface names are firmware data, never shell arguments or arbitrary paths.
	if !strings.HasPrefix(iface, "eth") || strings.ContainsAny(iface, "/.\r\n") || len(iface) > 15 {
		return 0, ""
	}
	p := filepath.Join(root, iface)
	if strings.TrimSpace(readSmallFile(filepath.Join(p, "carrier"))) != "1" {
		return 0, ""
	}
	v, _ := strconv.Atoi(strings.TrimSpace(readSmallFile(filepath.Join(p, "speed"))))
	duplex := strings.TrimSpace(readSmallFile(filepath.Join(p, "duplex")))
	if duplex != "full" && duplex != "half" {
		duplex = ""
	}
	if v < 0 || v > 100000 {
		v = 0
	}
	return v, duplex
}

func mapBand(channel int) string {
	if channel >= 1 && channel <= 14 {
		return "2.4GHz"
	}
	if channel >= 32 && channel <= 177 {
		return "5GHz"
	}
	return ""
}

func readMeshStationAliases(path string) map[string][]string {
	out := map[string][]string{}
	b, err := readLimitedFile(path, 256<<10)
	if err != nil {
		return out
	}
	for _, line := range bytes.Split(b, []byte("\n")) {
		var r struct{ IP, G2stamac, G5stamac string }
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		for _, raw := range []string{r.G2stamac, r.G5stamac} {
			if mac := normalizeDeviceMAC(raw); mac != "" {
				out[strings.TrimSpace(r.IP)] = append(out[strings.TrimSpace(r.IP)], mac)
			}
		}
	}
	return out
}

type deviceLease struct{ IP, Name string }

func parseDeviceLeases(s string) map[string][]deviceLease {
	out := map[string][]deviceLease{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || normalizeDeviceMAC(f[1]) == "" || !mapPrivateIP(f[2]) {
			continue
		}
		mac := normalizeDeviceMAC(f[1])
		out[mac] = append(out[mac], deviceLease{IP: f[2], Name: cleanDeviceText(f[3], 96)})
	}
	return out
}

func mapPrivateIP(s string) bool {
	ip, e := netip.ParseAddr(strings.TrimSpace(s))
	return e == nil && ip.IsPrivate() && ip.Is4()
}

func cleanDeviceText(s string, limit int) string {
	s = strings.TrimSpace(s)
	if s == "*" {
		return ""
	}
	r := []rune(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s))
	if len(r) > limit {
		r = r[:limit]
	}
	return string(r)
}

func buildNetworkMap(raw map[string]trafficDevice, stations map[string]stationReading, mesh MeshStats, aliases map[string][]string, leases map[string][]deviceLease, listen, localMAC string) *NetworkMap {
	out := &NetworkMap{Nodes: []NetworkMapNode{}, Devices: []NetworkMapDevice{}, Warnings: []string{}}
	ip, _, _ := net.SplitHostPort(listen)
	rootRole := "cap"
	if mesh.Role == "re" {
		rootRole = "re"
	}
	out.Nodes = append(out.Nodes, NetworkMapNode{ID: "local", Name: "BE10000 本机", IP: ip, MAC: localMAC, Role: rootRole, State: "online", Backhaul: "local", Quality: "unknown"})
	records := map[string]trafficDevice{}
	keys := make([]string, 0, len(raw))
	for key, r := range raw {
		mac := normalizeDeviceMAC(r.HW)
		if mac == "" {
			mac = normalizeDeviceMAC(key)
		}
		if mac != "" {
			if _, exists := records[mac]; exists {
				continue
			}
			records[mac] = r
			keys = append(keys, mac)
		}
	}
	sort.Strings(keys)
	nodeByMAC := map[string]string{localMAC: "local"}
	cacheIPs := map[string]bool{}
	for _, n := range mesh.Nodes {
		cacheIPs[n.IP] = true
	}
	// trafficd can be ready before xq_whc_quire after boot. Use its Mesh bit and
	// explicit interface, but never invent a wireless band or quality mask.
	for _, mac := range keys {
		r := records[mac]
		if r.IsAP&8 == 0 {
			continue
		}
		for _, address := range r.IPs {
			ip := strings.TrimSpace(address.IP)
			if !mapPrivateIP(ip) || cacheIPs[ip] {
				continue
			}
			backhaul := "unknown"
			if strings.HasPrefix(r.Interface, "eth") {
				backhaul = "ethernet"
			} else if safeStationInterface(r.Interface) {
				backhaul = "wireless"
			}
			mesh.Nodes = append(mesh.Nodes, MeshNodeStats{Name: r.Hostname, IP: ip, Backhaul: backhaul, Quality: "unknown"})
			out.Warnings = append(out.Warnings, "拓扑缓存未包含 "+ip+"，使用固件Mesh设备记录补充，未知频段与质量不推断")
			break
		}
	}
	for _, n := range mesh.Nodes {
		var r trafficDevice
		mac := ""
		for _, key := range keys {
			candidate := records[key]
			if candidate.IsAP&8 == 0 {
				continue
			}
			for _, address := range candidate.IPs {
				if strings.TrimSpace(address.IP) == n.IP {
					r, mac = candidate, key
				}
			}
		}
		id := mac
		if id == "" {
			id = "mesh:" + n.IP
		}
		var description struct{ Hardware, Locale string }
		_ = json.Unmarshal([]byte(r.Description), &description)
		name := cleanDeviceText(r.Hostname, 96)
		if name == "" {
			name = cleanDeviceText(n.Name, 96)
		}
		state := "unknown"
		if mac != "" {
			state = mapDeviceState(r)
		}
		node := NetworkMapNode{ID: id, Name: name, Model: cleanDeviceText(description.Hardware, 32), IP: n.IP, MAC: mac, Role: "re", State: state, Backhaul: n.Backhaul, Quality: n.Quality, Interface: cleanDeviceText(r.Interface, 32), StationAliases: aliases[n.IP]}
		if mac != "" && r.Parent == "" {
			node.ParentID = "local"
		} else if r.Parent != "" {
			node.ParentID = normalizeDeviceMAC(r.Parent)
		}
		if !mesh.Fresh && cacheIPs[n.IP] {
			node.Quality = "unknown"
			out.Warnings = append(out.Warnings, name+" 回程缓存过期，回程类型仅为历史记录")
		}
		if n.Backhaul == "ethernet" && node.ParentID == "local" && state == "online" {
			node.Port = cleanDeviceText(r.Port, 24)
		}
		for _, alias := range node.StationAliases {
			if sta, ok := stations[alias]; ok {
				node.Interface, node.SignalDBM, node.Channel = sta.Interface, sta.Signal, sta.Channel
				node.TXPhyMbps, node.RXPhyMbps = sta.TX, sta.RX
				node.State = "online"
				node.ParentID = "local"
			}
			nodeByMAC[alias] = id
		}
		if mac != "" {
			nodeByMAC[mac] = id
		}
		out.Nodes = append(out.Nodes, node)
	}
	if !mesh.Fresh && len(mesh.Nodes) == 0 {
		out.Warnings = append(out.Warnings, "暂未读取到新鲜Mesh拓扑；未知父节点不会猜测为主路由")
	}
	nodeNames := map[string]string{}
	nodeStates := map[string]string{}
	for _, n := range out.Nodes {
		nodeNames[n.ID] = n.Name
		nodeStates[n.ID] = n.State
	}
	for mac, sta := range stations {
		if _, ok := records[mac]; ok || nodeByMAC[mac] != "" {
			continue
		}
		online, age := 1, 0
		records[mac] = trafficDevice{HW: mac, Interface: sta.Interface, Assoc: &online, Age: &age}
		keys = append(keys, mac)
	}
	for _, mac := range keys {
		r := records[mac]
		if r.IsAP != 0 || nodeByMAC[mac] != "" {
			continue
		}
		d := NetworkMapDevice{MAC: mac, Name: cleanDeviceText(r.Hostname, 96), IPs: []string{}, KnownIPs: []string{}, State: mapDeviceState(r), ParentMAC: normalizeDeviceMAC(r.Parent), Connection: "unknown", Interface: cleanDeviceText(r.Interface, 32), Source: "trafficd"}
		if d.Name == "" {
			for _, lease := range leases[mac] {
				if lease.Name != "" {
					d.Name = lease.Name
					break
				}
			}
		}
		if d.Name == "" {
			d.Name = "未命名设备"
		}
		sort.SliceStable(r.IPs, func(i, j int) bool { return r.IPs[i].Age < r.IPs[j].Age })
		seen := map[string]bool{}
		for _, address := range r.IPs {
			v := strings.TrimSpace(address.IP)
			if mapPrivateIP(v) && !seen[v] && len(d.IPs) < 8 {
				d.IPs, seen[v] = append(d.IPs, v), true
			}
		}
		for _, lease := range leases[mac] {
			if !seen[lease.IP] && len(d.KnownIPs) < 8 {
				d.KnownIPs, seen[lease.IP] = append(d.KnownIPs, lease.IP), true
			}
		}
		if r.Parent == "" {
			d.NodeID = "local"
		} else {
			d.NodeID = nodeByMAC[d.ParentMAC]
			if d.NodeID == "" {
				d.LocationNote = "固件父节点尚未映射，不猜测所属节点"
			}
		}
		if safeStationInterface(r.Interface) {
			d.Connection = "wifi"
		} else if strings.HasPrefix(r.Interface, "eth") {
			d.Connection = "ethernet"
		}
		if sta, ok := stations[mac]; ok {
			d.NodeID, d.State, d.Connection, d.Source = "local", "online", "wifi", "wlanconfig"
			d.Interface, d.SignalDBM, d.Channel = sta.Interface, sta.Signal, sta.Channel
			d.TXPhyMbps, d.RXPhyMbps, d.Band = sta.TX, sta.RX, mapBand(sta.Channel)
			if r.Parent != "" {
				d.LocationNote = "本机实时关联优先于固件历史父节点"
			}
		} else if d.NodeID == "local" && d.State == "online" && r.WirelessAge != nil && *r.WirelessAge >= 0 && *r.WirelessAge <= 30 {
			d.SignalDBM = mapRawSignal(r.Signal)
			d.TXPhyMbps, d.RXPhyMbps = mapRawRate(r.TXRate), mapRawRate(r.RXRate)
		}
		if d.NodeID != "" && nodeStates[d.NodeID] != "online" && d.State == "online" {
			d.State = "unknown"
		}
		if d.State != "online" {
			d.LocationNote = "历史归属；离线或状态待确认，不代表当前连接"
		}
		if d.Connection == "ethernet" && d.NodeID == "local" && d.State == "online" {
			d.Port = cleanDeviceText(r.Port, 24)
		}
		d.Protocol = cleanDeviceText(r.Protocol, 64)
		d.NodeName = nodeNames[d.NodeID]
		out.Devices = append(out.Devices, d)
	}
	for _, d := range out.Devices {
		if d.State == "online" {
			for i := range out.Nodes {
				if out.Nodes[i].ID == d.NodeID {
					out.Nodes[i].OnlineDevices++
				}
			}
		}
	}
	sort.SliceStable(out.Devices, func(i, j int) bool {
		if out.Devices[i].State != out.Devices[j].State {
			return out.Devices[i].State == "online" || out.Devices[i].State == "unknown" && out.Devices[j].State == "offline"
		}
		return out.Devices[i].MAC < out.Devices[j].MAC
	})
	return out
}
