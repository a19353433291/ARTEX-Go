package server

import (
	"encoding/json"
	"log"

	"github.com/Autumn-27/artex/db"
)

// customAgentSkillVisibility binds shipped built-in skills to the non-builtin
// seeded agents (reporter, retester) created after db.Open. Mirrors
// db.builtinSkillVisibility and uses per-(agent, skill) one-time setting flags
// so a user's toggle-off is never resurrected on restart.
var customAgentSkillVisibility = []struct {
	agentKey  string
	skillName string
}{
	{agentKey: "reporter", skillName: "finding-evidence"},
	{agentKey: db.FindingRetestAgentKey, skillName: "finding-evidence"},
	{agentKey: db.FindingRetestAgentKey, skillName: "api-recon"},
}

func (s *Server) seedCustomAgentSkillVisibility() {
	pg := s.m.pg
	if pg == nil {
		return
	}
	for _, item := range customAgentSkillVisibility {
		flagKey := "custom_agent_skill_seed:" + item.agentKey + ":" + item.skillName
		if v, _, _ := pg.GetSetting(flagKey); v == "done" {
			continue
		}
		a, err := pg.GetAgentByKey(item.agentKey)
		if err != nil || a == nil {
			continue
		}
		if err := pg.ToggleSkillVisibility(a.ID, item.skillName, true); err != nil {
			log.Printf("[skills] seed %s -> %s failed: %v", item.skillName, item.agentKey, err)
			continue
		}
		_ = pg.SetSetting(flagKey, "done")
	}
}

// intelCommonBootstrap dynamically locates intel_common.py from:
//  1. $ARTEX_SKILL_DIR/intel-asset-lookup/scripts (shipped inside skills/)
//  2. $ARTEX_DATA_DIR/intel (legacy/override placement next to keys.json)
//
// Zero hardcoded machine paths; works on Linux, macOS, Windows, and Docker.
const intelCommonBootstrap = `import os, sys
for _d in (
    os.path.join(os.environ.get("ARTEX_SKILL_DIR", ""), "intel-asset-lookup", "scripts"),
    os.path.join(os.environ.get("ARTEX_DATA_DIR", ""), "intel"),
):
    if _d and os.path.isdir(_d) and _d not in sys.path:
        sys.path.insert(0, _d)
import intel_common as ic
`

type intelToolSpec struct {
	key         string
	description string
	schema      string
	code        string
	agents      []string
}

// builtinIntelTools defines the 5 external asset-discovery custom script tools
// (paired with the intel-asset-lookup skill). Seeded DISABLED by default so a
// fresh deployment without API keys in data/intel/keys.json does not spend LLM
// tool tokens on unconfigured sources; operators fill data/intel/keys.json (see
// skills/intel-asset-lookup/scripts/keys.example.json) and enable the desired
// tools in System -> Tools.
var builtinIntelTools = []intelToolSpec{
	{
		key:         "intel_fofa",
		description: `【资产测绘·FOFA】按 FOFA 语法检索互联网资产（域名/子域/同IP旁站/证书反查/ICP）。授权范围内用于扩展目标资产面。语法示例：domain="xxx.edu.cn"、cert="xxx.edu.cn"、ip="1.2.3.0/24"、title="教务系统"。返回 host|ip|port|domain|title|server|protocol|icp。额度用尽会提示改用 intel_zoomeye / intel_shodan。`,
		schema:      `{"type":"object","required":["q"],"properties":{"q":{"type":"string","description":"查询语法（各源原生语法，见工具描述示例）"},"size":{"type":"integer","description":"返回条数，默认 20，上限 100"},"monthly_limit":{"type":"integer","description":"本月本源自设调用上限，默认 100，用于额度保护"}}}`,
		agents:      []string{"worker", "auto", "pentest"},
		code: intelCommonBootstrap + `import json, base64, urllib.parse, urllib.request
p = ic.params()
q = (p.get("q") or p.get("query") or "").strip()
if not q:
    print('缺少参数 q。FOFA 语法示例：domain="xxx.edu.cn" / cert="xxx.edu.cn" / ip="1.2.3.0/24" / title="教务系统"')
    sys.exit(0)
c = ic.cred("fofa")
ic.quota("fofa", int(p.get("monthly_limit") or 100))
size = min(int(p.get("size") or 20), 100)
data = urllib.parse.urlencode({
    "email": c["email"], "key": c["key"],
    "qbase64": base64.b64encode(q.encode()).decode(),
    "size": size, "fields": "host,ip,port,domain,title,server,protocol,icp",
}).encode()
try:
    with urllib.request.urlopen(urllib.request.Request("https://fofa.info/api/v1/search/all", data=data,
            headers={"User-Agent": "artex-intel/1.0"}), timeout=30) as r:
        d = json.load(r)
except Exception as e:
    print("FOFA 请求失败:", e); sys.exit(0)
if d.get("error"):
    print("FOFA 返回错误:", d.get("errmsg")); sys.exit(0)
rows = d.get("results") or []
print(f"FOFA 命中 {d.get('size')} 条（本次返回 {len(rows)}），查询: {q}")
for row in rows:
    print(" | ".join(ic.trim(x, 60) for x in row))
`,
	},
	{
		key:         "intel_hunter",
		description: `【资产测绘·奇安信 Hunter】国内教育/企业资产覆盖好，但**账户需有权益积分**（当前为 0 时会明确报错并提示换源）。语法示例：domain="xxx.edu.cn" / ip="1.2.3.4" / web.title="教务" / cert="xxx.edu.cn"。返回 ip:port|domain|标题|组件。`,
		schema:      `{"type":"object","properties":{"q":{"type":"string","description":"查询语法（各源原生语法）"},"size":{"type":"integer","description":"返回条数，默认 20（Hunter 最小 10，上限 50/100）"},"monthly_limit":{"type":"integer","description":"本月本源自设调用上限，默认 100"}}}`,
		agents:      []string{"worker", "auto", "pentest"},
		code: intelCommonBootstrap + `import json, base64, urllib.parse, urllib.request
p = ic.params()
q = (p.get("q") or p.get("query") or "").strip()
if not q:
    print('缺少参数 q。Hunter 语法示例：domain="xxx.edu.cn" / ip="1.2.3.4" / web.title="教务" / cert="xxx.edu.cn"')
    sys.exit(0)
c = ic.cred("hunter")
ic.quota("hunter", int(p.get("monthly_limit") or 100))
size = max(10, min(int(p.get("size") or 20), 50))
b64 = base64.urlsafe_b64encode(q.encode()).decode()
url = ("https://hunter.qianxin.com/openApi/search?" + urllib.parse.urlencode({
    "api-key": c["key"], "search": b64, "page": 1, "page_size": size,
    "is_web": 3, "start_time": "", "end_time": ""}))
try:
    req = urllib.request.Request(url, headers={"User-Agent": "artex-intel/1.0", "Accept": "application/json"})
    with urllib.request.urlopen(req, timeout=40) as r:
        d = json.loads(r.read().decode("utf-8", "replace"))
except Exception as e:
    body = ""
    try:
        body = e.read().decode("utf-8", "replace")[:300]
    except Exception:
        pass
    print("Hunter 请求失败:", e, body,
          "\n提示：Hunter 需要实名认证后才有免费额度；额度用尽请改用 intel_quake 或 intel_zoomeye。")
    sys.exit(0)
if d.get("code") != 200:
    msg = d.get("message") or d.get("msg") or ""
    print("Hunter 返回错误:", d.get("code"), msg)
    if "积分" in str(msg) or d.get("code") == 40204:
        print("提示：Hunter 账户权益积分余额为 0，API 不可用。请改用 intel_quake 或其它可用源。")
    sys.exit(0)
data = d.get("data") or {}
arr = data.get("arr") or []
print(f"Hunter 命中 {data.get('total','?')} 条（本次返回 {len(arr)}），查询: {q}")
for it in arr:
    print(f"{it.get('ip','')}:{it.get('port','')} | {it.get('domain') or ''} | {ic.trim(it.get('web_title') or it.get('title'),45)} | {ic.trim(it.get('component'),25)}")
`,
	},
	{
		key:         "intel_quake",
		description: `【资产测绘·360 Quake】国内资产测绘源。语法示例：domain:"xxx.edu.cn" / ip:"1.2.3.4" / cert:"xxx.edu.cn" / title:"教务"。返回 ip:port|domain|地区|标题。`,
		schema:      `{"type":"object","properties":{"q":{"type":"string","description":"查询语法（各源原生语法）"},"size":{"type":"integer","description":"返回条数，默认 20，上限 100"},"monthly_limit":{"type":"integer","description":"本月本源自设调用上限，默认 100"}}}`,
		agents:      []string{"worker", "auto", "pentest"},
		code: intelCommonBootstrap + `import json
p = ic.params()
q = (p.get("q") or p.get("query") or "").strip()
if not q:
    print('缺少参数 q。Quake 语法示例：domain:"xxx.edu.cn" / ip:"1.2.3.4" / cert:"xxx.edu.cn" / title:"教务"')
    sys.exit(0)
c = ic.cred("quake")
ic.quota("quake", int(p.get("monthly_limit") or 100))
size = min(int(p.get("size") or 20), 100)
try:
    d = ic.post_json("https://quake.360.net/api/v3/search/quake_service",
                     {"query": q, "start": 0, "size": size, "ignore_cache": False, "include_ipv6": False},
                     {"X-QuakeToken": c["key"]})
except Exception as e:
    body = ""
    try:
        body = e.read().decode("utf-8", "replace")[:300]
    except Exception:
        pass
    print("Quake 请求失败:", e, body,
          "\n提示：请检查 X-QuakeToken 是否有效/额度是否用尽；可改用 intel_hunter 或 intel_zoomeye。")
    sys.exit(0)
if isinstance(d, dict) and d.get("code") not in (0, None):
    print("Quake 返回错误:", d.get("code"), d.get("message")); sys.exit(0)
items = d.get("data") or []
total = ((d.get("meta") or {}).get("pagination") or {}).get("total", "?")
print(f"Quake 命中 {total} 条（本次返回 {len(items)}），查询: {q}")
for it in items:
    loc = it.get("location") or {}
    svc = it.get("service") or {}
    print(f"{it.get('ip','')}:{it.get('port','')} | {it.get('domain') or ''} | {loc.get('country_cn') or ''}{loc.get('province_cn') or ''} | {ic.trim(svc.get('http',{}).get('title') if isinstance(svc.get('http'),dict) else '',40)}")
`,
	},
	{
		key:         "intel_shodan",
		description: `【资产测绘·Shodan】备用源。免费 OSS 计划只支持按 IP 查详情：参数 ip="1.2.3.4"（返回开放端口/主机名/组织/服务指纹）；语法搜索 q=... 需付费 membership。`,
		schema:      `{"type":"object","properties":{"q":{"type":"string","description":"查询语法（各源原生语法）"},"ip":{"type":"string","description":"按 IP 查详情（免费可用）"},"size":{"type":"integer","description":"返回条数，默认 20，上限 100"},"monthly_limit":{"type":"integer","description":"本月本源自设调用上限，默认 100"}}}`,
		agents:      []string{"worker", "auto", "pentest"},
		code: intelCommonBootstrap + `import urllib.parse
p = ic.params()
q = (p.get("q") or p.get("query") or "").strip()
ip = (p.get("ip") or "").strip()
c = ic.cred("shodan")
ic.quota("shodan", int(p.get("monthly_limit") or 100))

if ip:
    try:
        d = ic.get_json("https://api.shodan.io/shodan/host/" + urllib.parse.quote(ip) + "?key=" + c["key"])
    except Exception as e:
        print("Shodan 请求失败:", e); sys.exit(0)
    if isinstance(d, dict) and d.get("error"):
        print("Shodan 返回错误:", d["error"]); sys.exit(0)
    print(f"Shodan 主机详情 {ip}:")
    print(f"  开放端口: {', '.join(str(x) for x in (d.get('ports') or []))}")
    print(f"  主机名: {', '.join(d.get('hostnames') or [])}")
    print(f"  组织: {d.get('org','')} | 国家: {d.get('country_name','')} | OS: {d.get('os') or '?'}")
    for item in (d.get("data") or [])[:10]:
        print(f"  - {item.get('port')}/{item.get('transport','tcp')} {ic.trim(item.get('product'),20)} {ic.trim(item.get('version'),15)} | {ic.trim(item.get('data'),80)}")
    sys.exit(0)

if not q:
    print('缺少参数。用法：\n  - 按 IP 查详情（免费可用）: ip="1.2.3.4"\n  - 语法搜索（需付费 membership）: q=\'hostname:xxx.edu.cn\'')
    sys.exit(0)

try:
    d = ic.get_json("https://api.shodan.io/shodan/host/search?" + urllib.parse.urlencode({"key": c["key"], "query": q}))
except Exception as e:
    body = ""
    try:
        body = e.read().decode("utf-8", "replace")[:200]
    except Exception:
        pass
    print("Shodan 搜索失败:", e, body,
          "\n提示：免费 OSS 计划搜索需 membership；可改用 ip=\"x.x.x.x\" 单点查询，或改用 intel_zoomeye。")
    sys.exit(0)
if isinstance(d, dict) and d.get("error"):
    print("Shodan 返回错误:", d["error"]); sys.exit(0)
print(f"Shodan 命中 {d.get('total','?')} 条，查询: {q}")
for m in d.get("matches") or []:
    print(f"{m.get('ip_str','')}:{m.get('port','')} | {','.join(m.get('hostnames') or [])} | {ic.trim((m.get('data') or '')[:200],90)}")
`,
	},
	{
		key:         "intel_zoomeye",
		description: `【资产测绘·ZoomEye】FOFA 的备用源。v2 语法（不支持 site:）：domain:"xxx.edu.cn"、cert:"xxx.edu.cn"、ip:"1.2.3.4"、app:"nginx"。免费版数据可能不精确，返回结果仅作线索，需交叉验证后再入库。`,
		schema:      `{"type":"object","properties":{"q":{"type":"string","description":"ZoomEye v2 语法，例如 domain:\"xxx.edu.cn\" / cert:\"xxx.edu.cn\" / ip:\"1.2.3.4\""},"size":{"type":"integer","description":"返回条数，默认 20，上限 100"},"monthly_limit":{"type":"integer","description":"本月本源自设调用上限，默认 100"}}}`,
		agents:      []string{"worker", "auto", "pentest"},
		code: intelCommonBootstrap + `import json
p = ic.params()
q = (p.get("q") or p.get("query") or "").strip()
if not q:
    print('缺少参数 q。ZoomEye v2 语法示例（注意：不支持 site:，用 domain:）：domain:"xxx.edu.cn" / cert:"xxx.edu.cn" / ip:"1.2.3.4" / app:"nginx"')
    sys.exit(0)
c = ic.cred("zoomeye")
ic.quota("zoomeye", int(p.get("monthly_limit") or 100))
size = min(int(p.get("size") or 20), 100)
try:
    d = ic.post_json("https://api.zoomeye.org/v2/search",
                     {"q": q, "page": 1, "pagesize": size},
                     {"API-KEY": c["key"]})
except Exception as e:
    body = ""
    try:
        body = e.read().decode("utf-8", "replace")[:300]
    except Exception:
        pass
    print("ZoomEye 请求失败:", e, body); sys.exit(0)
if isinstance(d, dict) and d.get("error"):
    print("ZoomEye 返回错误:", d.get("error"), "|", d.get("message")); sys.exit(0)
items = (d.get("data") if isinstance(d, dict) else d) or []
print(f"ZoomEye 命中 {d.get('total','?') if isinstance(d, dict) else '?'} 条（本次返回 {len(items)}），查询: {q}")
if items:
    doms = [str(i.get("domain") or "") for i in items]
    key_tok = q.split(":")[-1].strip().strip('"').split(".")[0] if ":" in q else ""
    if key_tok and not any(key_tok in x for x in doms if x):
        print("⚠ 注意：返回样本的 domain 字段与查询不匹配，ZoomEye 免费版数据可能不精确/不完整，"
              "结果仅作线索，务必用 curl/PTR/证书实查交叉验证后再入库。")
for it in items:
    print(f"{it.get('ip','')}:{it.get('port','')} | {it.get('domain') or ''} | {ic.trim(it.get('title'),50)}")
`,
	},
}

func (s *Server) seedIntelCustomTools() {
	pg := s.m.pg
	if pg == nil {
		return
	}
	for _, spec := range builtinIntelTools {
		flagKey := "intel_tool_seed:" + spec.key
		if v, _, _ := pg.GetSetting(flagKey); v == "done" {
			continue
		}
		if existing, _ := pg.GetTool(spec.key); existing != nil {
			// Existing DB already defines this tool (e.g., migrated from 189);
			// never overwrite user customizations, just mark seeded.
			_ = pg.SetSetting(flagKey, "done")
			continue
		}
		execRaw, err := json.Marshal(scriptExec{Code: spec.code, TimeoutMs: 60000})
		if err != nil {
			continue
		}
		t := &db.Tool{
			Key:         spec.key,
			Description: spec.description,
			Schema:      json.RawMessage(spec.schema),
			Agents:      spec.agents,
			Enabled:     false,
			Kind:        "script",
			Exec:        execRaw,
			Deferred:    false,
		}
		if err := pg.CreateCustomTool(t); err != nil {
			log.Printf("[intel-tools] seed %s failed: %v", spec.key, err)
			continue
		}
		_ = pg.SetSetting(flagKey, "done")
	}
}
