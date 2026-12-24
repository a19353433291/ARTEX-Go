---
name: web-recon
description: 资产/JS/接口发现与未授权路径、密钥还原专项。当开始新目标、找不到接口、需要从 JS 提取 API/密钥/隐藏功能、或需要零身份找路径与密钥时调用。
---

# web-recon — 资产/JS/接口发现与未授权路径、密钥还原专项

## 何时调用

- 新目标/攻击面不清晰
- 找接口/隐藏功能/密钥
- JS/webpack/source map 分析
- 零身份未授权路径
- 子域/历史资产/备份泄露

## 30 秒分诊

1. 先收集：域名/IP/端口/指纹/证书/历史快照/JS 文件
2. JS 全量下载 → 提取接口、参数、密钥、隐藏路由
3. 零身份：按 5 源找路径，按指纹分流（302/405/空数组/NXDOMAIN）
4. 密钥/加密参：还原公钥/盐/签名算法后重打

## 首枪顺序

- JS 拆包：webpack chunk/source map 还原，提 API 与硬编码密钥
- 目录 fuzz：备份/`.git`/`/db`/`/admin`/`/actuator`
- 未授权路径：从同 IP 兄弟域/旧版本/移动端 API 还原
- 加密参数：getRsaKey/JSEncrypt → 取公钥自己加密
- 子域接管：CNAME 指向未占用服务
- 公开面找 key：GitHub/文档/招聘/公开 S3
- JS 里注释/atob/base64 藏口令与隐藏路由

## JS 渲染站点（SPA / Vue / React 后台）怎么抓

纯 curl 抓不到的（接口写在 JS 里、内容异步渲染），**先让真浏览器渲染再取**。命令已封装成 `pwcli`
（= root 无沙箱 + 走 8788 录制代理留痕 + 忽略 MITM 自签证书，三个坑都已处理）：

```bash
pwcli -s=<会话名> open "https://target/path"    # 开浏览器并导航
pwcli -s=<会话名> snapshot                      # 取页面结构（带元素 ref，可直接 click/fill）
pwcli -s=<会话名> eval "performance.getEntriesByType('resource').map(e=>e.name)"   # 全部已加载接口
pwcli -s=<会话名> eval "Object.keys(localStorage)"                                # 前端存储（token/配置）
pwcli -s=<会话名> screenshot                    # 截图存证（报告需要附图）
pwcli -s=<会话名> state-save ./auth.json        # 保存登录态，后续 state-load 复用免登录
pwcli -s=<会话名> close                         # 用完必须关
```

要点：
- **必须带 `-s=<会话名>`**，否则每条命令各开一个新会话，`eval` 会报 "browser is not open"；
- **必须 `close`**：这台机器只有 1.7G 内存，留着 browser 进程会把机器拖死；
- 走的是 8788 录制代理，所以**流量自动进「流量录制」**，可直接用 `traffic_search` 检索，报告证据链不断；
- 取结构优先用 `snapshot`（输出小、带 ref 可交互），不要 `eval` 整页 HTML（token 爆炸）；
- 遇到验证码/风控：`state-save` 保存一次登录态，后续复用，别反复登录触发封禁；
- 截图落在工作目录 `.playwright-cli/` 下，记得把文件路径写进 finding 证据。

## 知识库索引

> 全量索引 `knowledge/INDEX.md`（脚本生成，24 块，含主题与体积）。按主题定位，禁通读。

## 相关

- `web-auth-access` / `web-file-path` / `web-waf-bypass`

## 工具约定（本机已装，Bash 直接调）

| 工具 | 命令 | 说明 |
|---|---|---|
| nuclei | `/usr/local/bin/nuclei` | **必须带 `-no-stdin`**；模板 `/root/nuclei-templates` |
| httpx | `/usr/local/bin/httpx` | HTTP 探测 / 指纹 |
| katana | `/usr/local/bin/katana` | 爬虫 |
| ffuf | `/usr/bin/ffuf` | 目录 / vhost fuzz，字典 `/usr/share/seclists` |
| dalfox | `/usr/local/bin/dalfox` | XSS |
| sqlmap | `/usr/bin/sqlmap` | SQLi |

> **nuclei 一律带 `-no-stdin`（或 `< /dev/null`）**：在 SSH 会话、守护进程或管道未关闭 stdin 的环境下，
> nuclei 会阻塞在 `read(0)` 上——无输出、看起来卡死，直到超时；加 `-no-stdin` 后正常加载模板与扫描。
> 示例：`nuclei -u https://target -no-stdin -nc -duc -silent`、`nuclei -tl -no-stdin -silent | wc -l`。
