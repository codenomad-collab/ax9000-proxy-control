# DNS 与访问诊断、网页策略设置（0.12.0）

控制台新增独立的“访问诊断”和“策略设置”栏目，沿用现有登录、Host/Origin 检查和 CSRF 校验。没有增加常驻服务或第三方前端依赖。

## DNS 与访问诊断

输入域名或 HTTP/HTTPS 网址，可选局域网设备 IPv4。网址只取主机名，不保留路径、查询参数或登录信息；不接受 IP 字面量及自定义端口。HTTPS 连接目前只测443端口。

- 从 LAN DHCP 配置发现 IPv4 DNS、IPv6 DNS 配置，从正式 Mihomo 配置发现 DNS 模式、Fake-IP 段及本机代理端口。
- 分别向 DHCP 下发 DNS、路由器 DNS 和 Mihomo DNS 发送 A/AAAA 查询。每个查询最长3秒，UDP 截断时尝试 TCP；校验响应ID/问题、压缩名称及地址归属，避免将无关记录当作目标答案。
- 标出 Fake-IP，但不会将它直接判为故障。DHCP DNS 返回 Fake-IP 是继续核对上游/重定向路径的线索，不能单凭这一项证明存在 DNS 回流。
- 对可用的真实 IPv4 尝试普通 HTTPS 出站，并经本机 HTTP/mixed 代理尝试显式代理 HTTPS。展示 TCP、TLS、HTTP 阶段；TLS 保持证书校验，4xx/5xx 与传输失败分开显示。
- 显式代理探测通过本机连接源端口匹配 Mihomo `/connections`，有证据时展示规则与节点链路。可选设备地址只用于筛选该设备现有的目标域名/子域连接，不伪装成该设备发起探测。

普通出站仍可能被透明代理接管，不能称为“已证明运营商直连”。本机 DNS 结果不能替代手机的实际 DNS 路径；iCloud 专用代理、应用加密 DNS 和关联 CDN 需要在客户端继续核对。IPv6 DNS 是配置快照，不是对实际 RA/RDNSS 报文的抓取。没有匹配连接不等于设备未走代理。

总时限22秒，单实例同时只允许一项访问诊断；不自动循环，不新增测速内核。HTTPS 发送 HEAD，不保存页面正文，响应头读取有32KiB上限。DNS、响应及连接证据返回当前网页，不新增诊断历史文件。

## 网页策略设置

可编辑：轻量检测30–600秒、带宽检测5–1440分钟、冷却5–1440分钟、改善阈值10–80%、每日测速预算（单次样本量至10GiB）、节点名称正则（最多256字符）、候选地区。

地区筛选仅约束普通业务，AI 美国守护独立保留。仍只接受 Hysteria2/VLESS，并排除标注“避免晚高峰”“合适下载”的节点。筛选变化从后续检测中逐步生效，不立即将新节点强行加入当前池；YouTube/X仍需要各自的有效样本。阈值调整不会放宽 X 图片的原有退化限制。

域名规则最多100条，支持仅域名（DOMAIN）和域名及子域（DOMAIN-SUFFIX），可指定 DIRECT、AI-US-STABLE、YOUTUBE-2K、X-STABLE、GOOGLE-AUTO、AUTO。页面提供添加、编辑、上移、删除。DIRECT 是内核直连，不等同设备跳过 DNS 或透明接管。

本页规则带独立 YAML 行注释 `router-proxy-control:domain-policy`，仅删除有此标记的旧条目，不按域名猜测归属。既有 AI 美国规则保留在自定义规则前；不能将受保护的 AI 域名转出美国组。其他既有规则保留，删除本页规则后恢复原有匹配行为。

## 预览、事务与保护

1. 读取当前策略版本。预览返回规范化参数与候选策略/两份 YAML 的联合指纹，不返回控制器密钥、订阅URL或完整 YAML。
2. 编辑草稿使预览失效；网页刷新状态不覆盖草稿，重新载入可放弃草稿。结构预览不冒称已经通过内核校验。
3. 保存获取检测锁、模式操作锁及与AI守护共享的文件锁；正在检测时返回409并保留草稿。版本或文件变化、未知字段、超限、错误正则均拒绝。
4. 正式配置与模板分别渲染并经 CrashCore 校验，确认原件未变后备份、原子替换、热加载。再核对 fallback 候选与内核实际有序域名规则，最后才保存策略并更新运行期参数。失败恢复原配置并重新加载；发生回滚失败会明确报告。
5. 今日账本不因策略保存重建或归零。普通质量调整暂停时也可保存，既有手动固定会恢复，保存不等于恢复自动。雷神模式及Mihomo未就绪时仅可预览。

预算单独编辑接口仍保留。原有重要状态保存策略未变；配置备份仅保留最近三份本功能备份，清理同时处理新增的 `policy.json`，不会因策略快照而阻止目录轮换。退出或取消保存时尽量回滚，但不提供断电期间多文件替换绝对原子性的保证；正式升级备份和审计账本应保留。

## API

| 接口 | 方法 | 作用 |
|---|---|---|
| `/api/access-diagnostics` | GET / POST | 读取发现的DNS配置 / 单次诊断，POST字段domain、可选client_ip |
| `/api/policy` | GET | 当前settings、revision、地区/目标枚举和预算边界 |
| `/api/policy/preview` | POST | revision + 完整settings，返回preview指纹 |
| `/api/policy/apply` | POST | revision + preview + 相同settings，验证并提交 |

settings包含 `check_seconds`、`quality_seconds`、`cooldown_seconds`、`improvement_percent`、`daily_bytes`、`candidate_filter`、`allowed_regions`、`domain_rules`。域名项为 `{"domain":"mathufo.com","match":"suffix","target":"DIRECT"}`，规则存放在已有 smart-routing.json 中，无额外数据库。

## 验证

Go竞态及后端回归覆盖DNS压缩/负回答/无关记录、UDP→TCP回退、DHCP分段发现、TLS证书校验、鉴权/CSRF、规则归属与AI优先级、策略落盘及重载、并发与陈旧预览、内核/热加载/实际规则/策略写入失败回滚、暂停状态与手动固定、备份轮换。前端辅助函数使用Node单测，页面需另做真实浏览器交互和响应式验收；夹具通过不等于实机网络通过。
