(function (root) {
  "use strict";
  function nodePath(id, nodes) {
    const byID = new Map((nodes || []).map(n => [n.id, n]));
    const path = [], visited = new Set();
    while (id && byID.has(id) && !visited.has(id) && path.length < 12) {
      visited.add(id);
      const n = byID.get(id);
      path.unshift(n.name || n.model || "未知节点");
      id = n.parent_id;
    }
    if (id && (visited.has(id) || !byID.has(id))) path.unshift("上级待确认");
    return path.join(" → ");
  }
  function filterDevices(devices, query, node, status) {
    const q = String(query || "").trim().toLowerCase();
    const compact = q.replace(/[:-]/g, "");
    return (devices || []).filter(d => {
      if (node && (node === "unknown" ? Boolean(d.node_id) : d.node_id !== node)) return false;
      if (status && status !== "all" && d.state !== status) return false;
      if (!q) return true;
      const text = [d.name, d.mac, d.node_name, ...(d.ips || []), ...(d.known_ips || [])].join(" ").toLowerCase();
      return text.includes(q) || compact.length >= 6 && String(d.mac || "").replace(/[:-]/g, "").toLowerCase().includes(compact);
    });
  }
  function stateLabel(state, fresh) {
    if (!fresh) return "旧快照";
    return ({online: "在线", offline: "离线 · 历史归属", unknown: "状态待确认"})[state] || "状态待确认";
  }
  function connectionLabel(d) {
    if (d.connection === "wifi") return `Wi-Fi · ${d.band || "频段未上报"}${d.channel ? ` · 信道 ${d.channel}` : ""}`;
    if (d.connection === "ethernet") return "有线网络";
    return "接入方式待确认";
  }
  function physicalRate(d) {
    if (d.connection !== "wifi") return "";
    const rate = n => Number(n) > 0 && Number.isFinite(Number(n)) ? `${Number(n).toFixed(1).replace(/\.0$/, "")} Mbps` : "未上报";
    return `AP 发送 ${rate(d.tx_phy_mbps)} / 接收 ${rate(d.rx_phy_mbps)}`;
  }
  const api = {nodePath, filterDevices, stateLabel, connectionLabel, physicalRate};
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.NetworkView = api;
})(typeof globalThis === "undefined" ? this : globalThis);
