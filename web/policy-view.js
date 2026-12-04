(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.policyView = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  function domain(value) {
    let text = String(value).trim();
    if (text.startsWith('*.')) text = text.slice(2);
    if (/^https?:\/\//i.test(text)) {
      const url = new URL(text);
      if (url.username || url.password || (url.port && !['80','443'].includes(url.port))) throw new Error('域名不能包含登录信息或其他端口');
      text = url.hostname;
    }
    text = text.toLowerCase().replace(/\.$/, '');
    if (text.length > 253 || !text.includes('.') || /^\d+(?:\.\d+){3}$/.test(text) || text.split('.').some(x => !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(x))) throw new Error('请输入完整域名；通配符可使用 *.example.com');
    return text;
  }
  function changes(before, after) {
    const labels = {check_seconds:'轻量检测（秒）',quality_seconds:'带宽检测间隔（秒）',cooldown_seconds:'切换冷却（秒）',improvement_percent:'改善阈值（%）',daily_bytes:'每日预算',candidate_filter:'节点筛选',allowed_regions:'候选地区',domain_rules:'域名规则'};
    return Object.entries(labels).filter(([key]) => JSON.stringify(before[key]) !== JSON.stringify(after[key])).map(([key,label])=>({key,label,before:before[key],after:after[key]}));
  }
  function probeLabel(p) {
    if (p.status === 'skipped') return '未执行';
    if (p.status === 'ok') return p.http_status >= 400 ? '已收到站点响应' : '连接完成';
    return {tcp:'TCP 失败',proxy_connect:'代理连接失败',tls:'TLS / 证书失败',http:'HTTPS 响应失败',dns:'DNS 未就绪'}[p.stage] || '检测未完成';
  }
  function formatChain(chains) { return [...(chains || [])].reverse().join(' → '); }
  return {domain, changes, probeLabel, formatChain};
});
