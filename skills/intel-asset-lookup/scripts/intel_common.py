"""共享：密钥读取、额度计数、HTTP JSON 请求。所有 intel_* 自定义工具共用。"""
import json, os, sys, time, urllib.request, urllib.parse

def _resolve_base():
    if os.environ.get("ARTEX_INTEL_DIR", "").strip():
        return os.environ["ARTEX_INTEL_DIR"].strip()
    if os.environ.get("ARTEX_DATA_DIR", "").strip():
        return os.path.join(os.environ["ARTEX_DATA_DIR"].strip(), "intel")
    return os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..", "data", "intel")

BASE = os.path.abspath(_resolve_base())
KEYS = os.path.join(BASE, "keys.json")
USAGE = os.path.join(BASE, "usage.json")

def load_keys():
    try:
        with open(KEYS, encoding="utf-8") as f:
            return json.load(f)
    except Exception:
        return {}

def cred(provider):
    """返回该 provider 的凭据 dict；未配置时打印友好提示并退出（agent 会照此放弃该源）。"""
    c = (load_keys().get(provider) or {})
    need = {"fofa": ["email", "key"], "zoomeye": ["key"], "shodan": ["key"],
            "hunter": ["key"], "quake": ["key"]}[provider]
    missing = [k for k in need if not str(c.get(k) or "").strip()]
    if missing:
        print(f"[{provider}] 未配置：缺少 {','.join(missing)}。"
              f"管理员需编辑 {KEYS} 填入 {provider} 凭据后重试。")
        sys.exit(0)
    return c

def quota(provider, limit):
    """当日/月度调用计数 + 超额提醒。"""
    os.makedirs(BASE, exist_ok=True)
    d = {}
    try:
        with open(USAGE, encoding="utf-8") as f:
            d = json.load(f)
    except Exception:
        pass
    month = time.strftime("%Y-%m")
    e = d.setdefault(provider, {}).setdefault(month, {"used": 0, "limit": limit})
    e["limit"] = limit
    if e["used"] >= limit:
        print(f"[{provider}] 本月配额已用 {e['used']}/{limit}，请改用其它情报源（intel_zoomeye / intel_shodan）或联系管理员。")
        sys.exit(0)
    e["used"] += 1
    try:
        tmp = USAGE + ".tmp"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(d, f, ensure_ascii=False, indent=1)
        os.replace(tmp, USAGE)
    except Exception:
        pass
    print(f"[{provider}] 本月用量 {e['used']}/{limit}")
    return e["used"]

def get_json(url, headers=None, timeout=30):
    req = urllib.request.Request(url, headers=headers or {"User-Agent": "artex-intel/1.0"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read().decode("utf-8", "replace"))

def post_json(url, payload, headers=None, timeout=30):
    body = json.dumps(payload).encode()
    h = {"Content-Type": "application/json", "User-Agent": "artex-intel/1.0"}
    h.update(headers or {})
    req = urllib.request.Request(url, data=body, headers=h)
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read().decode("utf-8", "replace"))

def params():
    try:
        return json.load(sys.stdin) or {}
    except Exception:
        return {}

def trim(s, n=200):
    s = str(s or "").replace("\n", " ")
    return s[:n]
