const policyEditor = { loaded:false, dirty:false, busy:false, revision:'', preview:'', baseline:null, rules:[], editing:-1 };
const regionNames = {US:'美国',JP:'日本',SG:'新加坡',HK:'香港',TW:'台湾',KR:'韩国',GB:'英国',DE:'德国',FR:'法国',NL:'荷兰',CA:'加拿大',AU:'澳大利亚',OTHER:'其他'};
function toolFeedback(id,text,error=false) { const el=$(id);el.textContent=text;el.className=error?'form-error':'form-success'; }
function invalidatePolicyPreview() {
  policyEditor.dirty=true;policyEditor.preview='';$('#policy-apply').disabled=true;
  $('#policy-preview-output').innerHTML='';toolFeedback('#policy-feedback','草稿已修改，请预览后保存。');
}
function renderPolicyRules() {
  const rows=policyEditor.rules;
  $('#policy-rule-list').innerHTML=rows.length ? rows.map((r,i)=>`<div class="domain-rule-row"><div><strong>${escapeHTML(r.domain)}</strong><span class="subvalue">${r.match==='suffix'?'域名及子域':'仅此域名'} → ${escapeHTML(r.target)}</span></div><div class="domain-rule-actions"><button class="button ghost" type="button" data-rule-action="edit" data-rule-index="${i}" aria-label="编辑规则 ${escapeHTML(r.domain)}">编辑</button><button class="button ghost" type="button" data-rule-action="up" data-rule-index="${i}" ${i===0?'disabled':''} aria-label="上移规则 ${escapeHTML(r.domain)}">↑</button><button class="button ghost" type="button" data-rule-action="remove" data-rule-index="${i}" aria-label="删除规则 ${escapeHTML(r.domain)}">删除</button></div></div>`).join('') : '<p class="muted empty-tool-state">本页尚未添加域名规则；原有规则仍保留。</p>';
}
function fillWebPolicy(settings) {
  $('#policy-check').value=settings.check_seconds;$('#policy-quality').value=settings.quality_seconds/60;
  $('#policy-cooldown').value=settings.cooldown_seconds/60;$('#policy-improvement').value=settings.improvement_percent;
  $('#policy-budget').value=settings.daily_bytes/1073741824;$('#policy-filter').value=settings.candidate_filter;
  $$('#policy-regions input').forEach(x=>x.checked=(settings.allowed_regions||[]).includes(x.value));
  policyEditor.rules=structuredClone(settings.domain_rules||[]);policyEditor.editing=-1;$('#policy-add-rule').textContent='添加规则';$('#policy-domain').value='';renderPolicyRules();
}
async function refreshWebPolicy(force=false) {
  if(policyEditor.dirty&&!force) return;
  try {
    const d=await api('/api/policy');
    $('#policy-regions').innerHTML=d.regions.map(code=>`<label><input type="checkbox" value="${escapeHTML(code)}">${escapeHTML(regionNames[code]||code)}</label>`).join('');
    $('#policy-target').innerHTML=d.targets.map(target=>`<option value="${escapeHTML(target)}">${escapeHTML(target==='DIRECT'?'DIRECT · 直连':target)}</option>`).join('');
    policyEditor.minBudget=d.budget_min_bytes||8388608;$("#policy-budget").min=policyEditor.minBudget/1073741824;policyEditor.baseline=structuredClone(d.settings);policyEditor.revision=d.revision;policyEditor.preview='';policyEditor.dirty=false;policyEditor.loaded=true;
    fillWebPolicy(d.settings);$('#policy-apply').disabled=true;$('#policy-preview-output').innerHTML='';toolFeedback('#policy-feedback','已载入当前策略。');
  } catch(e) {toolFeedback('#policy-feedback',e.message,true);}
}
$('#web-policy-form').addEventListener('input',invalidatePolicyPreview);
$('#web-policy-form').addEventListener('change',invalidatePolicyPreview);
$('#policy-add-rule').addEventListener('click',()=>{
  try {
    const rule={domain:policyView.domain($('#policy-domain').value),match:$('#policy-match').value,target:$('#policy-target').value};
    if($('#policy-domain').value.trim().startsWith('*.')&&rule.match!=='suffix') throw new Error('使用 *. 通配符时，请选择“域名及子域”。');
    if(policyEditor.rules.some((r,i)=>i!==policyEditor.editing&&r.domain===rule.domain&&r.match===rule.match)) throw new Error('相同匹配方式的域名已存在，请编辑原规则。');
    if(policyEditor.editing<0){if(policyEditor.rules.length>=100)throw new Error('域名规则最多100条');policyEditor.rules.push(rule);}else policyEditor.rules[policyEditor.editing]=rule;
    policyEditor.editing=-1;$('#policy-add-rule').textContent='添加规则';$('#policy-domain').value='';$('#policy-rule-feedback').textContent='';renderPolicyRules();invalidatePolicyPreview();
  }catch(e){$('#policy-rule-feedback').textContent=e.message;}
});
$('#policy-rule-list').addEventListener('click',event=>{
  const button=event.target.closest('[data-rule-action]');if(!button||policyEditor.busy)return;
  const i=Number(button.dataset.ruleIndex),action=button.dataset.ruleAction,r=policyEditor.rules[i];if(!r)return;
  if(action==='edit'){policyEditor.editing=i;$('#policy-domain').value=r.domain;$('#policy-match').value=r.match;$('#policy-target').value=r.target;$('#policy-add-rule').textContent='更新规则';$('#policy-domain').focus();return;}
  if(action==='remove')policyEditor.rules.splice(i,1);
  if(action==='up'&&i>0)[policyEditor.rules[i-1],policyEditor.rules[i]]=[policyEditor.rules[i],policyEditor.rules[i-1]];
  policyEditor.editing=-1;$('#policy-add-rule').textContent='添加规则';renderPolicyRules();invalidatePolicyPreview();
});
function readWebPolicy() {
  if(!policyEditor.loaded) throw new Error('请先载入当前策略');
  const b=routingView.parseBudget($('#policy-budget').value, policyEditor.minBudget||8388608,10737418240);if(b.error)throw new Error(b.error);
  return {check_seconds:Number($('#policy-check').value),quality_seconds:Number($('#policy-quality').value)*60,cooldown_seconds:Number($('#policy-cooldown').value)*60,improvement_percent:Number($('#policy-improvement').value),daily_bytes:b.bytes,candidate_filter:$('#policy-filter').value.trim(),allowed_regions:$$('#policy-regions input:checked').map(x=>x.value),domain_rules:structuredClone(policyEditor.rules)};
}
function describePolicyValue(v,key) {
 if(key==='daily_bytes')return `${Number(v)/1073741824} GiB`;
 if(Array.isArray(v))return v.length?v.map(x=>typeof x==='object'?`${x.domain}（${x.match==='suffix'?'域名及子域':'仅此域名'}） → ${x.target}`:regionNames[x]||x).join('；'):'无';
 return String(v);
}
function setPolicyBusy(busy) {
 policyEditor.busy=busy;$('#policy-preview').disabled=busy;$('#policy-reload').disabled=busy;
 $('#policy-apply').disabled=busy||!policyEditor.preview;
 // Freeze the submitted draft while the server commits it.
 $$('#web-policy-form input, #web-policy-form select, #policy-add-rule, #policy-rule-list button').forEach(x=>x.disabled=busy);
 if(!busy)renderPolicyRules();
}
$('#web-policy-form').addEventListener('submit',async event=>{
 event.preventDefault();if(policyEditor.busy)return;
 try {
  const settings=readWebPolicy();setPolicyBusy(true);toolFeedback('#policy-feedback','正在生成变更预览…');
  const d=await api('/api/policy/preview',{method:'POST',body:JSON.stringify({revision:policyEditor.revision,settings})});
  policyEditor.preview=d.preview;const changes=policyView.changes(policyEditor.baseline,d.settings);
  $('#policy-preview-output').innerHTML=`<h3>即将应用的变更</h3>${changes.length?changes.map(c=>`<div class="policy-change"><strong>${escapeHTML(c.label)}</strong><span>原：${escapeHTML(describePolicyValue(c.before,c.key))}</span><span>新：${escapeHTML(describePolicyValue(c.after,c.key))}</span></div>`).join(''):'<p class="muted">参数与当前策略一致；保存仍会校验当前配置。</p>'}<p class="muted">${escapeHTML(d.message)}</p><ul>${d.notes.map(n=>`<li>${escapeHTML(n)}</li>`).join('')}</ul>`;
  toolFeedback('#policy-feedback','预览已生成，确认变更后点击“保存并应用”。');
 }catch(e){policyEditor.preview='';toolFeedback('#policy-feedback',e.message,true);}finally{setPolicyBusy(false);}
});
$('#policy-apply').addEventListener('click',async()=>{
 if(policyEditor.busy||!policyEditor.preview)return;
 try {
  const settings=readWebPolicy();setPolicyBusy(true);toolFeedback('#policy-feedback','正在校验内核并应用策略，请稍候…');
  const d=await api('/api/policy/apply',{method:'POST',body:JSON.stringify({revision:policyEditor.revision,preview:policyEditor.preview,settings})});
  policyEditor.minBudget=d.budget_min_bytes||8388608;$("#policy-budget").min=policyEditor.minBudget/1073741824;policyEditor.baseline=structuredClone(d.settings);policyEditor.revision=d.revision;policyEditor.dirty=false;policyEditor.preview='';$('#policy-preview-output').innerHTML='';fillWebPolicy(d.settings);toolFeedback('#policy-feedback',d.message);
 }catch(e){policyEditor.preview='';toolFeedback('#policy-feedback',e.message+(e.status===409?'；草稿保留，可重新预览或载入最新策略。':''),true);}finally{setPolicyBusy(false);}
});
$('#policy-reload').addEventListener('click',()=>refreshWebPolicy(true));

async function refreshAccessConfig() {
 try {const c=await api('/api/access-diagnostics');$('#access-config').textContent=`DHCP IPv4 DNS：${c.dhcp_dns.join('、')||'未从配置读取到'}；Mihomo DNS 模式：${c.dns_mode||'未发现'}。IPv6 DNS 配置：${c.dhcp_ipv6_dns.join('、')||'未配置或未发现'}。`;}catch(e){$('#access-config').textContent=e.message;}
}
function accessProbeCard(label,p) {
 const path=policyView.formatChain(p.route?.chains);
 return `<article class="panel"><h3>${escapeHTML(label)}</h3><p class="${p.status==='ok'?'form-success':'muted'}">${escapeHTML(policyView.probeLabel(p))}</p><dl class="probe-metrics"><div><dt>TCP</dt><dd>${p.tcp_ms??'—'} ms</dd></div><div><dt>TLS</dt><dd>${p.tls_ms??'—'} ms</dd></div><div><dt>HTTP</dt><dd>${p.http_status||'—'}</dd></div></dl>${p.address?`<p class="tiny probe-route">${p.route?'本机代理入口':'测试连接地址'}：${escapeHTML(p.address)}</p>`:''}${p.error?`<p class="muted">${escapeHTML(p.error)}</p>`:''}${path?`<p class="probe-route">实际链路：${escapeHTML(path)}</p><p class="tiny">规则：${escapeHTML(p.route.rule)} ${escapeHTML(p.route.rule_payload||'')}</p>`:'<p class="tiny">未取得该探测的连接链路证据。</p>'}</article>`;
}
function renderAccessResult(d) {
 $('#access-results').innerHTML=`<article class="panel tools-panel"><div class="panel-heading"><h2>${escapeHTML(d.domain)}</h2><span class="muted">${escapeHTML(formatTime(d.at))}</span></div><h3>DNS 解析结果</h3><div class="tool-table-wrap"><table class="tool-table"><thead><tr><th>查询路径</th><th>类型</th><th>结果</th><th>耗时</th></tr></thead><tbody>${d.dns.map(x=>`<tr><td>${escapeHTML(x.label)}<small>${escapeHTML(x.server)}</small></td><td>${escapeHTML(x.type)}</td><td>${x.fake_ip?'<span class="badge warning">Fake-IP</span> ':''}${escapeHTML(x.answers?.join('、')||x.error||({empty:'无此类型记录',nxdomain:'域名不存在',servfail:'服务器解析失败',refused:'服务器拒绝查询'}[x.status]||x.status))}</td><td>${x.duration_ms} ms</td></tr>`).join('')}</tbody></table></div></article><div class="diagnostic-probe-grid">${accessProbeCard('普通 HTTPS 出站（IPv4）',d.direct)}${accessProbeCard('显式代理 HTTPS',d.proxy)}</div><article class="panel tools-panel"><h3>判断与证据边界</h3><ul>${[...d.summary,...d.limitations].map(x=>`<li>${escapeHTML(x)}</li>`).join('')}</ul><h3>匹配的现有连接${d.client_ip?' · '+escapeHTML(d.client_ip):''}</h3>${d.observed_connections.length?d.observed_connections.map(x=>`<p class="probe-route">${escapeHTML(x.source_ip)} · ${escapeHTML(x.host)}<br>${escapeHTML(policyView.formatChain(x.chains)||'无链路信息')}<br><span class="tiny">${escapeHTML(x.rule)} ${escapeHTML(x.rule_payload||'')}</span></p>`).join(''):'<p class="muted">当前没有可展示的匹配连接；不会据此判断设备走了哪条链路。</p>'}</article>`;
}
$('#access-diagnostic-form').addEventListener('submit',async event=>{
 event.preventDefault();const button=$('#access-run');if(button.disabled)return;
 try {
  const domain=policyView.domain($('#access-domain').value);button.disabled=true;toolFeedback('#access-feedback','正在查询 DNS 并检查 HTTPS，最长约22秒…');
  const d=await api('/api/access-diagnostics',{method:'POST',body:JSON.stringify({domain,client_ip:$('#access-client').value.trim()})});renderAccessResult(d);toolFeedback('#access-feedback','诊断完成；下方已区分实测结果和证据边界。');
 }catch(e){toolFeedback('#access-feedback',e.message,true);}finally{button.disabled=false;}
});
restoreSession();
