"use strict";
const networkPage = {result: null, busy: false, poll: null, node: "", query: "", status: "online"};

async function refreshNetworkMap() {
  if (networkPage.busy) return;
  networkPage.busy = true;
  try {
    networkPage.result = await api("/api/network-map");
    renderNetworkMap();
    if (networkPage.result.running && !networkPage.poll) {
      networkPage.poll = setTimeout(() => {
        networkPage.poll = null;
        if (state.activeView === "mesh" && state.visible && state.csrf) refreshNetworkMap();
      }, 1000);
    }
  } catch (err) {
    if (err.message.includes("登录")) return;
    $("#network-map-state").textContent = "连接中断";
    $("#network-map-state").className = "status-pill warning";
    $("#network-map-message").textContent = `无法刷新：${err.message}。已有内容是历史快照。`;
    if (networkPage.result) {
      networkPage.result.available = false;
      renderNetworkMap(false);
    }
  } finally { networkPage.busy = false; }
}

function networkFresh() {
  const r = networkPage.result;
  if (!r || !r.available || !r.collected_at) return false;
  const age = (Date.now() - Date.parse(r.collected_at)) / 1000;
  return Number.isFinite(age) && age >= -60 && age <= 45;
}

function networkSignal(value) {
  return Number.isInteger(value) && value < 0 && value >= -127 ? `${value} dBm` : "未上报";
}

function networkLink(speed, duplex) {
  if (!(Number(speed) > 0)) return "协商速率未上报";
  return `${Number(speed)}M${duplex === "full" ? " · 全双工" : duplex === "half" ? " · 半双工" : ""}`;
}

function renderNetworkMap(updateMessage = true) {
  const r = networkPage.result;
  if (!r) return;
  const fresh = networkFresh(), data = r.data;
  const pill = $("#network-map-state");
  if (updateMessage) {
    pill.textContent = fresh ? (r.running ? "更新中" : "快照正常") : data ? "旧快照" : r.running ? "采集中" : "不可用";
    pill.className = `status-pill ${fresh ? "online" : data || !r.running ? "warning" : "offline"}`;
    $("#network-map-message").textContent = `${r.message || ""}${data ? ` · ${formatTime(r.collected_at)}` : ""}`;
  }
  if (!data) {
    $("#network-map-nodes").innerHTML = `<div class="network-empty muted">${r.running ? "正在读取固件设备表与本机无线关联，请稍候。" : "暂时无法取得设备快照；不会据此把所有设备判为离线。"}</div>`;
    $("#network-map-devices").innerHTML = '<div class="network-empty muted">等待设备信息</div>';
    return;
  }
  const nodes = data.nodes || [], devices = data.devices || [];
  $("#network-map-summary").textContent = `${nodes.length} 个路由节点 · ${devices.filter(d => d.state === "online").length} 台${fresh ? "在线" : "快照在线"}设备 · ${devices.length} 条设备记录`;
  const backhauls = {local: "本机", ethernet: "有线回程", wireless: "无线回程（频段未上报）", "5ghz": "5GHz 无线回程", "2.4ghz": "2.4GHz 无线回程", hybrid: "混合回程", unknown: "回程待确认"};
  const quality = {good: "固件质量：良好", mixed: "固件质量：混合", poor: "固件质量：较差", unknown: "质量未确认"};
  $("#network-map-nodes").innerHTML = nodes.map(n => {
    const nodeFresh = fresh && n.state === "online";
    const link = !nodeFresh && n.backhaul !== "local" ? "当前链路未确认" : n.backhaul === "ethernet" ? `${n.port ? `${n.port} · ` : ""}${networkLink(n.speed_mbps, n.duplex)}` : n.backhaul !== "local" && n.signal_dbm != null ? `回程信号 ${networkSignal(n.signal_dbm)} · 信道 ${n.channel || "未知"}` : "";
    const path = NetworkView.nodePath(n.id, nodes);
    return `<button type="button" class="network-node panel${networkPage.node === n.id ? " selected" : ""}${!nodeFresh ? " uncertain" : ""}" data-locate-node="${escapeHTML(n.id)}" aria-pressed="${networkPage.node === n.id}">
      <div class="network-node-top"><strong>${escapeHTML(n.name)}</strong><span class="status-pill ${nodeFresh ? "online" : "offline"}">${NetworkView.stateLabel(n.state, fresh)}</span></div>
      <p class="network-node-address">${escapeHTML(n.ip || "IP 未上报")}${n.model ? ` · ${escapeHTML(n.model)}` : ""}</p>
      <p>${escapeHTML(backhauls[n.backhaul] || backhauls.unknown)}${n.backhaul === "local" ? " · 拓扑本机" : ` · ${quality[n.quality] || quality.unknown}`}</p>
      ${link ? `<p>${escapeHTML(link)}</p>` : ""}
      ${nodeFresh && n.tx_phy_mbps > 0 ? `<p>回程 PHY：AP 发 ${Number(n.tx_phy_mbps)} / 收 ${Number(n.rx_phy_mbps) || "未知"} Mbps</p>` : ""}
      <p class="tiny network-path">${escapeHTML(path)}</p><span class="network-node-count">${Number(n.online_devices) || 0} 台${fresh ? "在线" : "快照在线"}设备 · 点击筛选</span>
    </button>`;
  }).join("");
  const select = $("#network-node-filter"), current = networkPage.node;
  select.innerHTML = '<option value="">全部节点</option>' + nodes.map(n => `<option value="${escapeHTML(n.id)}">${escapeHTML(n.name)} · ${escapeHTML(n.ip || n.id)}</option>`).join("") + '<option value="unknown">归属未知</option>';
  if (current && current !== "unknown" && !nodes.some(n => n.id === current)) {
    networkPage.node = "";
  }
  select.value = networkPage.node;
  const warnings = (data.warnings || []).slice(0, 12);
  $("#network-map-warnings").textContent = warnings.join("；");
  $("#network-map-warnings").classList.toggle("hidden", warnings.length === 0);
  renderLocatedDevices();
  const moves = (r.moves || []).slice(0, 12);
  $("#network-map-moves").innerHTML = moves.length ? moves.map(m => `<li><span>${escapeHTML(formatTime(m.at))}</span><strong>${escapeHTML(m.name)}</strong><p>${escapeHTML(m.from)} → ${escapeHTML(m.to)}</p></li>`).join("") : '<li class="muted">本次控制台运行期间尚未观察到在线设备的节点或接口变化。</li>';
}

function renderLocatedDevices() {
  const data = networkPage.result?.data;
  if (!data) return;
  const fresh = networkFresh();
  const all = data.devices || [];
  const found = NetworkView.filterDevices(all, networkPage.query, networkPage.node, networkPage.status);
  $("#network-device-count").textContent = `显示 ${found.length} / ${all.length} 条记录`;
  $("#network-map-devices").innerHTML = found.length ? found.map(d => {
    const confirmed = fresh && d.state === "online";
    const path = d.node_id ? NetworkView.nodePath(d.node_id, data.nodes || []) : "归属未知";
    const wired = d.connection === "ethernet" ? `<div><dt>主路由上联</dt><dd>${d.port ? `${escapeHTML(d.port)} · ` : ""}${escapeHTML(d.interface || "接口未上报")} · ${confirmed ? networkLink(d.speed_mbps, d.duplex) : "当前链路未确认"}</dd></div>` : `<div><dt>信号 / PHY</dt><dd>${confirmed ? networkSignal(d.signal_dbm) : "当前信号未确认"}<small>${confirmed ? escapeHTML(NetworkView.physicalRate(d)) : "PHY 未确认"}</small></dd></div>`;
    const ip = (d.ips || [])[0] || (d.known_ips || [])[0];
    return `<article class="network-device${confirmed ? "" : " uncertain"}">
      <div class="network-node-top"><strong>${escapeHTML(d.name)}</strong><span class="status-pill ${confirmed ? "online" : "offline"}">${NetworkView.stateLabel(d.state, fresh)}</span></div>
      <p class="network-device-address">${escapeHTML((d.ips || []).join(" · ") || "IP 未上报")}</p><p class="tiny network-mac">${escapeHTML(d.mac)}</p>
      ${(d.known_ips || []).length ? `<p class="tiny">其他租约/历史地址：${escapeHTML(d.known_ips.join(" · "))}</p>` : ""}
      <dl><div><dt>${confirmed ? "连接位置" : "记录位置"}</dt><dd>${escapeHTML(path)}</dd></div><div><dt>接入方式</dt><dd>${escapeHTML(NetworkView.connectionLabel(d))}${d.connection === "wifi" && d.interface ? `<small>${escapeHTML(d.interface)}${d.protocol ? ` · ${escapeHTML(d.protocol)}` : ""}</small>` : ""}</dd></div>${wired}</dl>
      ${d.location_note ? `<p class="tiny warning-text">${escapeHTML(d.location_note)}</p>` : ""}
      <div class="network-device-footer"><span class="tiny">${d.source === "wlanconfig" ? "本机实时关联" : "固件设备表"}</span>${ip ? `<button type="button" class="button ghost" data-device-diagnose="${escapeHTML(ip)}">访问诊断</button>` : ""}</div>
    </article>`;
  }).join("") : '<div class="network-empty muted">没有匹配记录。可切换“全部状态”，查看离线设备的历史归属。</div>';
}

$("#network-device-query").addEventListener("input", event => {
  networkPage.query = event.target.value;
  renderLocatedDevices();
});
$("#network-node-filter").addEventListener("change", event => {
  networkPage.node = event.target.value;
  renderNetworkMap();
});
$("#network-status-filter").addEventListener("change", event => {
  networkPage.status = event.target.value;
  renderLocatedDevices();
});
$("#network-map-nodes").addEventListener("click", event => {
  const node = event.target.closest("[data-locate-node]");
  if (!node) return;
  networkPage.node = networkPage.node === node.dataset.locateNode ? "" : node.dataset.locateNode;
  renderNetworkMap();
});
$("#network-map-devices").addEventListener("click", event => {
  const button = event.target.closest("[data-device-diagnose]");
  if (!button) return;
  $("#access-client").value = button.dataset.deviceDiagnose;
  selectView("diagnose");
  $("#access-domain").focus();
  toast("已填写设备IP；请输入要诊断的域名。测试仍由路由器发起。");
});
setInterval(() => {
  if (state.activeView === "mesh" && state.visible && state.csrf) refreshNetworkMap();
}, 10000);
