package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const mapFixture = `{
 "02:00:00:00:00:02":{"hw":"02:00:00:00:00:02","is_ap":8,"hostname":"有线节点","ifname":"eth1","assoc":1,"ageing_timer":10,"port":"LAN2","portspeed":"2500M","description":"{\"hardware\":\"RA70\",\"sn\":\"private-serial\"}","ip_list":[{"ip":"192.168.88.2"}]},
 "02:00:00:00:00:03":{"hw":"02:00:00:00:00:03","is_ap":8,"hostname":"无线节点","ifname":"wl5","assoc":1,"ageing_timer":15,"ip_list":[{"ip":"192.168.88.3"}]},
 "02:00:00:00:01:01":{"hw":"02:00:00:00:01:01","parent":"02:00:00:00:00:02","hostname":"Apple TV","ifname":"wl2","assoc":1,"ageing_timer":12,"port":"LAN2","portspeed":"2500M","ip_list":[{"ip":"192.168.88.74","ageing_timer":2}]},
 "02:00:00:00:01:02":{"hw":"02:00:00:00:01:02","parent":"02:00:00:00:00:03","hostname":"手机","ifname":"wl0","assoc":0,"ip_list":[{"ip":"192.168.88.182","ageing_timer":999}]},
 "02:00:00:00:01:03":{"hw":"02:00:00:00:01:03","parent":"02:00:00:00:ff:ff","hostname":"未知父节点","ifname":"wl0","assoc":1,"ageing_timer":5,"ip_list":[{"ip":"192.168.88.90"}]},
 "02:00:00:00:01:04":{"hw":"02:00:00:00:01:04","hostname":"NAS","ifname":"eth2","assoc":1,"ageing_timer":5,"port":"LAN3","portspeed":"2500M","ip_list":[{"ip":"192.168.88.165"}]},
 "02:00:00:00:01:05":{"hw":"02:00:00:00:01:05","hostname":"旧记录","ifname":"wl1","assoc":1,"ageing_timer":500,"signal":"-40","nego_tx_rate":"2400Mbps","wireless_ageing":999,"ip_list":[{"ip":"192.168.88.91"}]}
}`

const mapStations = `ADDR AID CHAN TXRATE RXRATE RSSI MINRSSI
02:00:00:00:01:02 1 149 960M 576M -64 -80
02:00:00:00:00:13 1 40 288M 144M -69 -71
02:00:00:00:01:06 1 40 NaNM 6M -128 -128
 RSSI is combined over chains in dBm
`

func networkMapFixture(t *testing.T) *NetworkMap {
	t.Helper()
	var records map[string]trafficDevice
	if err := json.Unmarshal([]byte(mapFixture), &records); err != nil {
		t.Fatal(err)
	}
	mesh := MeshStats{Enabled: true, Role: "cap", Fresh: true, Nodes: []MeshNodeStats{{Name: "有线", IP: "192.168.88.2", Backhaul: "ethernet", Quality: "good", Online: true}, {Name: "无线", IP: "192.168.88.3", Backhaul: "5ghz", Quality: "poor", Online: true}}}
	leases := parseDeviceLeases("9999999999 02:00:00:00:01:01 192.168.88.73 apple-tv *\n")
	return buildNetworkMap(records, parseStationReadings(mapStations, "wl2"), mesh, map[string][]string{"192.168.88.3": {"02:00:00:00:00:13"}}, leases, "192.168.88.1:9098", "02:00:00:00:00:01")
}

func mapFindDevice(t *testing.T, d *NetworkMap, mac string) NetworkMapDevice {
	t.Helper()
	for _, x := range d.Devices {
		if x.MAC == mac {
			return x
		}
	}
	t.Fatal("missing device", mac)
	return NetworkMapDevice{}
}

func TestNetworkMapSeparatesParentPortFromWirelessRate(t *testing.T) {
	d := networkMapFixture(t)
	v := mapFindDevice(t, d, "02:00:00:00:01:01")
	if v.NodeID != "02:00:00:00:00:02" || v.Connection != "wifi" || v.Port != "" || v.SpeedMbps != 0 || v.SignalDBM != nil || v.TXPhyMbps != 0 || v.Band != "" {
		t.Fatalf("remote inherited Ethernet data was presented as client radio data: %+v", v)
	}
	if len(v.IPs) != 1 || v.IPs[0] != "192.168.88.74" || len(v.KnownIPs) != 1 || v.KnownIPs[0] != "192.168.88.73" {
		t.Fatalf("historical lease masqueraded as current IP: %+v", v)
	}
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "private-serial") || strings.Contains(string(b), "description") {
		t.Fatal("raw router description leaked through API")
	}
}

func TestNetworkMapLiveLocalAssociationOverridesStaleRemoteParent(t *testing.T) {
	d := networkMapFixture(t)
	v := mapFindDevice(t, d, "02:00:00:00:01:02")
	if v.NodeID != "local" || v.State != "online" || v.Source != "wlanconfig" || v.SignalDBM == nil || *v.SignalDBM != -64 || v.Channel != 149 || v.Band != "5GHz" || v.TXPhyMbps != 960 {
		t.Fatalf("real local association was ignored: %+v", v)
	}
	if len(d.Nodes) != 3 || d.Nodes[2].SignalDBM == nil || *d.Nodes[2].SignalDBM != -69 || d.Nodes[2].TXPhyMbps != 288 {
		t.Fatalf("Mesh station alias did not resolve wireless backhaul: %+v", d.Nodes)
	}
	if len(d.Devices) != 5 {
		t.Fatalf("router or backhaul station was counted as an end device: %d", len(d.Devices))
	}
}

func TestNetworkMapUnknownAndStaleAreNotGuessedAsOnline(t *testing.T) {
	d := networkMapFixture(t)
	unknown := mapFindDevice(t, d, "02:00:00:00:01:03")
	if unknown.NodeID != "" || !strings.Contains(unknown.LocationNote, "尚未映射") {
		t.Fatal("unmapped parent was assigned to main router", unknown)
	}
	stale := mapFindDevice(t, d, "02:00:00:00:01:05")
	if stale.State != "unknown" || stale.SignalDBM != nil || stale.TXPhyMbps != 0 {
		t.Fatal("stale wireless metrics presented as live", stale)
	}
	var records map[string]trafficDevice
	_ = json.Unmarshal([]byte(mapFixture), &records)
	r := records["02:00:00:00:00:02"]
	x := 0
	r.Assoc = &x
	records["02:00:00:00:00:02"] = r
	mesh := MeshStats{Fresh: false, Nodes: []MeshNodeStats{{IP: "192.168.88.2", Backhaul: "ethernet", Quality: "good"}}}
	got := buildNetworkMap(records, nil, mesh, nil, nil, "192.168.88.1:9098", "")
	client := mapFindDevice(t, got, "02:00:00:00:01:01")
	if client.State != "unknown" || got.Nodes[1].Quality != "unknown" || len(got.Warnings) == 0 {
		t.Fatal("offline parent / stale topology accepted as confirmed online")
	}
}

func TestNetworkMapLateMeshCacheAndStationOnlyClient(t *testing.T) {
	var records map[string]trafficDevice
	_ = json.Unmarshal([]byte(mapFixture), &records)
	stations := parseStationReadings("02:00:00:00:01:99 1 10 72M 72M -55", "wl1")
	d := buildNetworkMap(records, stations, MeshStats{}, nil, nil, "192.168.88.1:9098", "")
	if len(d.Nodes) != 3 || d.Nodes[2].Backhaul != "wireless" || d.Nodes[2].Quality != "unknown" {
		t.Fatalf("late cache lost live Mesh records or invented wireless band: %+v", d.Nodes)
	}
	v := mapFindDevice(t, d, "02:00:00:00:01:99")
	if v.State != "online" || v.Source != "wlanconfig" || len(v.IPs) != 0 || v.SignalDBM == nil {
		t.Fatal("station-only client was dropped", v)
	}
	v = mapFindDevice(t, d, "02:00:00:00:01:01")
	if v.NodeID != "02:00:00:00:00:02" {
		t.Fatal("parent identification was pinned to absent startup cache")
	}
}

func TestNetworkMapParsingRejectsInvalidInputs(t *testing.T) {
	for _, mac := range []string{"ff:ff:ff:ff:ff:ff", "00:00:00:00:00:00", "../eth0", "02:00:00:00:01:02:03:04"} {
		if normalizeDeviceMAC(mac) != "" {
			t.Fatal("invalid MAC accepted", mac)
		}
	}
	for _, n := range []string{"wl0;reboot", "wl0/../../eth0", "wifi0", "eth2", "wl0\n"} {
		if safeStationInterface(n) {
			t.Fatal("unsafe radio interface", n)
		}
	}
	for _, n := range []string{"NaN", "+Inf", "-1", "100001M"} {
		if parseMapRate(n) != 0 {
			t.Fatal("invalid rate", n)
		}
	}
	if len(parseStationReadings(mapStations, "wl2")) != 2 || mapRawSignal(json.RawMessage(`"0"`)) != nil {
		t.Fatal("invalid station or RSSI accepted")
	}
	var b networkOutput
	if _, e := b.Write(make([]byte, (2<<20)+1)); e == nil || b.Len() != 0 {
		t.Fatal("command output limit not enforced")
	}
}

func TestNetworkMapCollectorFixedReadOnlyCommandsAndLiveLink(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"br-lan", "wl2", "eth2"} {
		if e := os.MkdirAll(filepath.Join(dir, name), 0o700); e != nil {
			t.Fatal(e)
		}
	}
	for name, value := range map[string]string{"br-lan/address": "02:00:00:00:00:01", "eth2/carrier": "1", "eth2/speed": "2500", "eth2/duplex": "full"} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); e != nil {
			t.Fatal(e)
		}
	}
	c := newNetworkMapCollector(testConfig("unused-password"), nil)
	c.sysNet, c.leasesPath, c.cfg.MeshConfigPath, c.cfg.MeshNodesPath = dir, filepath.Join(dir, "leases"), "", ""
	c.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 4*time.Second {
			t.Fatal("command has no bounded timeout")
		}
		switch name {
		case c.ubus:
			if strings.Join(args, " ") != `-t 3 call trafficd hw {"detail":true,"wlan":true,"port":true}` {
				t.Fatal("unexpected mutable ubus call", args)
			}
			return []byte(mapFixture), nil
		case c.wlanconfig:
			if strings.Join(args, " ") != "wl2 list sta" {
				t.Fatal("unexpected station command", args)
			}
			return []byte(mapStations), nil
		}
		t.Fatal("unexpected executable", name)
		return nil, nil
	}
	d, e := c.Collect(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	nas := mapFindDevice(t, d, "02:00:00:00:01:04")
	if nas.SpeedMbps != 2500 || nas.Duplex != "full" || nas.Port != "LAN3" {
		t.Fatal("live sysfs port was not used", nas)
	}
	if e := os.WriteFile(filepath.Join(dir, "eth2/carrier"), []byte("0"), 0o600); e != nil {
		t.Fatal(e)
	}
	if speed, _ := readMapLink(dir, "eth2"); speed != 0 {
		t.Fatal("link without carrier still has live speed")
	}
	c.run = func(context.Context, string, ...string) ([]byte, error) { return []byte("not-json"), nil }
	if _, e = c.Collect(context.Background()); e == nil {
		t.Fatal("invalid source became an empty healthy network")
	}
}

func TestNetworkMapMonitorSingleSamplerAndFailureKeepsOldSnapshot(t *testing.T) {
	m := newNetworkMapMonitor(nil)
	var calls atomic.Int32
	release := make(chan struct{})
	m.collect = func(context.Context) (*NetworkMap, error) {
		calls.Add(1)
		<-release
		return networkMapFixture(t), nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); m.snapshot() }()
	}
	wg.Wait()
	for deadline := time.Now().Add(time.Second); calls.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatal("parallel requests launched extra collectors", calls.Load())
	}
	close(release)
	var r NetworkMapResponse
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		r = m.snapshot()
		if r.Available {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !r.Available || r.Data == nil {
		t.Fatal("sample never completed")
	}
	m.collect = func(context.Context) (*NetworkMap, error) { return nil, errors.New("unavailable") }
	m.sample()
	r = m.snapshot()
	if r.Available || r.Data == nil || r.CollectedAt.IsZero() {
		t.Fatal("failed collector discarded old snapshot or claimed live success")
	}
	m.mu.Lock()
	m.result.Available = true
	m.result.CollectedAt = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	if m.snapshot().Available {
		t.Fatal("old data still marked available")
	}
	m.collect = func(context.Context) (*NetworkMap, error) { panic("bad firmware response") }
	m.sample()
	if m.snapshot().Running || m.snapshot().Available {
		t.Fatal("collector panic blocked future sampling or claimed success")
	}
}

func TestNetworkMapMovementBoundedAndOfflineDoesNotImplyRoaming(t *testing.T) {
	m := newNetworkMapMonitor(nil)
	current := NetworkMapDevice{MAC: "02:00:00:00:01:01", Name: "test", State: "online", NodeID: "one", NodeName: "one", Interface: "wl0"}
	m.collect = func(context.Context) (*NetworkMap, error) {
		return &NetworkMap{Devices: []NetworkMapDevice{current}}, nil
	}
	m.sample()
	for i := 0; i < 80; i++ {
		if i%2 == 0 {
			current.NodeID, current.NodeName = "two", "two"
		} else {
			current.NodeID, current.NodeName = "one", "one"
		}
		m.sample()
	}
	if len(m.result.Moves) != 64 || len(m.locations) != 1 {
		t.Fatal("history not bounded")
	}
	m.result.Moves = nil
	current.State, current.NodeID = "offline", "three"
	m.sample()
	current.State = "online"
	m.sample()
	if len(m.result.Moves) != 0 {
		t.Fatal("offline history was interpreted as a live roam")
	}
}

func TestNetworkMapAPIAuthenticatedAndReadOnly(t *testing.T) {
	a := newApp(testConfig("unused-password"))
	request := func(method string, auth bool) int {
		r := httptest.NewRequest(method, "/api/network-map", nil)
		r.Host = a.cfg.Listen
		if auth {
			id, csrf, _, err := a.auth.create()
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: id})
			r.Header.Set("Origin", "http://"+a.cfg.Listen)
			r.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, r)
		return w.Code
	}
	if request("GET", false) != 401 || request("POST", true) != 405 {
		t.Fatal("network map is not auth protected / read-only")
	}
	a.networkMap.collect = func(context.Context) (*NetworkMap, error) { return networkMapFixture(t), nil }
	if request("GET", true) != 200 {
		t.Fatal("authenticated read failed")
	}
	for deadline := time.Now().Add(time.Second); a.networkMap.snapshot().Running && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
}
