(function (root) {
  "use strict";

  const GiB = 1024 ** 3;
  function samplePresentation(group, now = Date.now()) {
    const at = Date.parse(group.sampled_at || "");
    const ttl = Number(group.sample_ttl_seconds || 2700);
    const hasSample = Number.isFinite(at) && !String(group.sampled_at).startsWith("0001-");
    const age = Number.isFinite(group.sample_age_seconds) ? Math.max(0, group.sample_age_seconds) : Math.max(0, (now - at) / 1000);
    const fallback = !hasSample ? "missing" : age > ttl || at > now + 60000 ? "stale" : "fresh";
    const status = ["missing", "stale", "failed", "fresh"].includes(group.sample_state) ? group.sample_state : fallback;
    const media = group.sample_kind === "x-media";
    const source = media ? "X 图片与视频" : "通用下载";
    const speed = Number(group.mbps || 0).toFixed(1);
    const ageText = age < 60 ? "刚刚" : age < 3600 ? `${Math.floor(age / 60)} 分钟前` : `${Math.floor(age / 3600)} 小时前`;
    const badges = {fresh: "有效样本", stale: "已过期", failed: "验证未完成", missing: "待测速"};
    let title = "尚无下载样本";
    if (status === "fresh") title = `${media ? "X 视频样本" : "下载样本"} ${speed} Mbps`;
    if (status === "stale") title = Number(group.mbps) > 0 ? `历史测速 ${speed} Mbps` : "历史验证结果";
    if (status === "failed") title = "本轮样本不可用";
    let detail = status === "missing" ? "活跃使用时按计划检测" : `${source} · ${ageText}`;
    if (status === "stale") detail += " · 不参与当前择优";
    if (status === "failed") detail = group.sample_error || "样本未通过验证，保留现有线路";
    const image = media && Number(group.image_ms) > 0 ? `图片响应 ${(group.image_ms / 1000).toFixed(2)} 秒` : "";
    return {status, badge: badges[status], title, detail, image};
  }

  function parseBudget(raw, minBytes, maxBytes) {
    const text = String(raw).trim();
    const value = Number(text);
    if (!text || !Number.isFinite(value) || value <= 0) return {error: "请输入有效的每日预算"};
    if (value < minBytes / GiB || value > maxBytes / GiB) return {error: `预算需在 ${minBytes / GiB}–${maxBytes / GiB} GiB 之间`};
    const bytes = Math.round(value * GiB);
    if (!Number.isSafeInteger(bytes) || bytes < minBytes || bytes > maxBytes) return {error: "预算超出允许范围"};
    return {bytes};
  }

  const api = {samplePresentation, parseBudget};
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.routingView = api;
})(globalThis);
