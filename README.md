# torch-announce

给桌面端 / 移动端客户端用的极简公告系统。单二进制、零数据库、公告带签名。

为 [TorchLauncher](https://github.com/MPEapple/TorchLauncher) 写的，但不绑定它：任何需要「给已发布的客户端推送通知」的项目都能直接用。

## 它解决什么问题

客户端一旦发出去，你就没法再改它了。要告诉用户「这个版本有 bug，先别升」「今晚服务器维护」「1.6.0 已发布」，只能靠一个外挂的接口。这个接口最容易出的事不是崩，是这三件：

1. **推给了不该推的人**。给 1.6.0 用户看的升级提示，1.4.0 用户也弹一遍，等于骚扰。
2. **被改了内容**。你的客户端是开源分发的，任何人都能编译一个改版；如果公告走明文 HTTP，中间人也能塞一条「请到 xxx 下载最新版」。
3. **每次启动都全量拉一遍**。移动端流量和电都金贵。

对应的三个设计：

- **目标条件**：每条公告可以限定启动器版本区间、游戏版本、渠道。客户端把版本号带上来，服务端只回它该看到的。
- **ECDSA P-256 签名**：服务端用私钥签，客户端内置公钥验。验不过就当没收到。
- **ETag + 304**：内容没变时一个字节都不下。响应头是 `no-cache` 而不是 `max-age`：紧急公告要能立刻到，缓存正文得不偿失。

## 快速开始

```bash
go run .                      # 监听 :8080，首次启动自动生成密钥和管理令牌
# 打开 http://localhost:8080/admin/
```

管理令牌写在 `data/admin-token`，首次启动的日志里也会打印。想自己指定就设环境变量 `TORCH_ANNOUNCE_TOKEN`。

Docker：

```bash
docker build -t torch-announce .
docker run -d --name announce -p 8080:8080 \
  -v "$PWD/data:/data" \
  -e BASE_URL=https://announce.example.com \
  torch-announce
```

## 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `ADDR` | `:8080` | 监听地址 |
| `DATA_DIR` | `data` | 数据目录：公告 JSON、签名私钥、上传的图片与附件 |
| `BASE_URL` | 空 | 站点对外地址。设了之后上传接口返回绝对 URL，客户端不用自己拼 |
| `TORCH_ANNOUNCE_TOKEN` | 自动生成 | 管理接口令牌 |
| `MAX_FILE_MB` | `100` | 单个附件大小上限。按你的磁盘和带宽调 |
| `MAX_STORE_MB` | `2048` | 附件 + 图片**合计**的容量上限，超了返回 507。只算附件的话图片就是绕过上限的旁路 |

## 数据

```
data/
├── announcements.json   # 公告本体，人工可读，可直接改（改完重启）
├── signing.key          # ECDSA 私钥（PEM）。换机部署要一起搬走
├── admin-token          # 管理令牌
├── media/               # 上传的图片 / GIF，文件名是内容哈希
└── files/<哈希前16位>/   # 附件，按内容哈希分目录，目录里保留原始文件名
```

只有这几个文件，备份直接 `tar` 走。**`signing.key` 丢了等于所有客户端都验签失败**，必须一起备份。

`data/.lock` 是单实例锁：同一个 `DATA_DIR` 起第二个进程会直接报错退出。两个进程各写一份 JSON 时，后会把自己的旧内存整体写回去，看起来正常但公告会一条条消失，所以宁可起不来。

上次被 `kill -9` / OOM 打断留下的 `upload-*` 临时文件，会在下次启动时清掉（只清超过一小时的），否则它们会一直算进配额。

## HTTP 接口

客户端用：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/v1/feed?launcher=&mc=&channel=` | 返回 `{payload, sig}`。带 `If-None-Match` 可拿到 304 |
| GET | `/v1/pubkey` | `{alg, key}`，公钥是 base64 的 X.509 SubjectPublicKeyInfo，缓存一天 |
| GET | `/v1/posts/{id}` | 服务端渲染好的整页 HTML，给 WebView 用。**草稿只有带管理令牌才返回 200**，否则 404 |
| GET | `/media/{name}` | 上传的图片，响应头带一年 `immutable` |
| GET | `/files/{hash}/{name}` | 附件下载。**一律 `attachment` + `octet-stream`**，浏览器不会打开它 |
| GET | `/healthz` | 存活探针 |

管理用（`Authorization: Bearer <token>`）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/admin/` | 管理界面（内嵌在二进制里） |
| GET | `/admin/api/announcements` | 全量列表，含草稿 |
| POST | `/admin/api/announcements` | 新建 |
| PUT | `/admin/api/announcements/{id}` | 整体覆盖 |
| DELETE | `/admin/api/announcements/{id}` | 删除 |
| POST | `/admin/api/preview` | `{body, format}` → HTML 片段，供管理页预览 |
| POST | `/admin/api/media` | multipart `file`，≤10 MB，只收 PNG/JPEG/GIF/WebP（正文里显示的图） |
| POST | `/admin/api/files` | multipart `file`，**任意格式**，≤`MAX_FILE_MB`（附件下载） |
| GET | `/admin/api/orphans` | 列出磁盘上没有任何公告引用的文件（含字节数）。只报告，不动磁盘 |
| DELETE | `/admin/api/orphans?confirm=1` | 删掉上面那些文件。**必须带 `confirm=1`**，不带只回 400 |

令牌连续错 10 次会将来源限速 5 分钟（返回 429 并带 `Retry-After`）。来源地址默认取直连地址，只有当直连方是本机/内网代理时才采用 `X-Forwarded-For`——直接暴露公网时任何人都能伪造那个头。

### feed 的响应

```json
{
  "payload": "eyJ2IjoxLCJpdGVtcyI6W119",
  "sig": "MEYCIQ..."
}
```

`payload` 是 base64 的 JSON 原始字节。**先验签、再解析**，顺序不能反：一旦先反序列化再重新序列化，字段顺序和数字格式都可能变，签名必然对不上。所以这里刻意用 base64 传递原字节。

payload 解析后：

```json
{"v":1,"items":[{"id":"…","title":"…","body":"…","format":"markdown","level":"warning",
  "pinned":false,"dismissible":true,"media":[{"url":"https://…/a.png","kind":"png"}],
  "attachments":[{"name":"整合包.zip","url":"https://…/files/ab12…/整合包.zip","size":52428800,"sha256":"…"}],
  "doc_url":"…","doc_title":"…","updated_at":"2026-12-22T07:20:09Z"}]}
```

## 一条公告长什么样

```json
{
  "title": "1.6.0 已发布",
  "body": "## 更新\n\n- 修复整合包解压失败\n- 新增 Java 25 支持",
  "format": "markdown",
  "level": "warning",
  "published": true,
  "dismissible": true,
  "media": [{"url": "https://…/a.png", "kind": "png", "alt": "截图"}],
  "attachments": [
    {"name": "启动参数.zip", "url": "https://…/files/9f3c…/启动参数.zip", "size": 20480, "sha256": "9f3c…"}
  ],
  "doc_url": "https://example.com/changelog",
  "doc_title": "完整更新日志",
  "targets": {"launcher_min": "1.5.0", "launcher_max": "1.5.9", "mc": ["1.20.1"], "channel": ["stable"]},
  "expires_at": "2027-01-01T00:00:00Z"
}
```

- `format`：`plain` 原样显示（保留换行），`markdown` 走 GFM 渲染
- `level`：`info` / `warning` / `critical`，前两个由客户端自己决定样式，`critical` 建议做成不可忽略的弹窗
- `targets` 全空表示所有人可见；**客户端没带某个维度时，限定了该维度的公告不会推给它**（宁可漏发，不要把新版本提示塞给老版本）
- `media` 会出现在 feed 里，也自动渲染在 HTML 页面底部；Markdown 正文里插图时建议同时写进 `media`，这样不支持 Markdown 的老客户端也能显示
- `attachments` 是**任意格式的附件**，服务端原样存、原样给，不做转码也不做内容检查。客户端一般渲染成一行「文件名 + 大小 + 下载」；正文里要引用某个附件时，直接在 Markdown 里写 `[文件名](附件 url)`，两种入口指向同一个地址
- 附件 URL 里带原始文件名（已做安全化），下载时 `Content-Disposition` 会把名字还原，用户存下来还是 `启动参数.zip` 而不是一串哈希

## 安全边界

- Markdown 渲染走 goldmark 默认配置，原始 HTML 被转义，写 `<script>` 也不会执行
- 图片上传只认魔数，扩展名由服务端决定；SVG 明确拒收（可携带脚本）
- **附件不做格式限制**，所以下载响应强制 `Content-Disposition: attachment` + `application/octet-stream` + `nosniff`：用户传一个 `.html` 上来，也不会在我们的域名下被当成网页执行
- 文件名统一过一遍安全化（去路径、去控制字符、限长保扩展名），`../` 这类名字落不了盘
- 媒体和附件都按内容哈希命名，同样内容不会存两份
- 管理接口用 Bearer 令牌，比较时是等长逐字节，不提前返回
- TLS 不在这里做：部署在反向代理 / 云应用网关后面，让它终止 HTTPS

## 附件

图片和附件的区别只有一个：图片要在公告里**显示**，附件是给人**下载**的。所以是两个接口、两套限制。

| | 图片 `/admin/api/media` | 附件 `/admin/api/files` |
|---|---|---|
| 格式 | PNG/JPEG/GIF/WebP | 任意 |
| 判定 | 读魔数，不信扩展名 | 不判定 |
| 大小 | 10 MB | `MAX_FILE_MB`，默认 100 MB |
| 落地 | `media/<sha16>.<ext>` | `files/<sha16>/<原文件名>` |
| 响应 | `image/*`，可内联、一年缓存 | `octet-stream` + `attachment`，一年缓存 |

上传是流式的：边写临时文件边算 SHA-256，不把整个文件读进内存，所以 100 MB 的包在 256 MB 容器的云应用上也能收。写完才发现超限就删掉临时文件，不会占着空间。

容量用 `MAX_STORE_MB` 卡住，口径是 `files/` 加 `media/` 的合计。每次上传前扫一遍求和——几十上百个文件，不值得为此维护计数文件，也不会因为计数漂移导致配额失效。**配额算的是已落地文件，不含这次的临时文件**，所以求和在创建临时文件之前做，否则小配额下第一个文件永远传不进去。

服务端只当仓库，不分析内容。要查毒、要禁 `.exe`，应该在网关或客户端做，不是在这里加一条永远追不完的白名单。

## 部署

- 雨云云应用（RCA）：见 [deploy/rainyun-rca.md](deploy/rainyun-rca.md)
- 任何 Docker 环境：`docker-compose.yml` 里已经写好

## 客户端接入

Kotlin / Android 的完整示例见 [docs/client-kotlin.md](docs/client-kotlin.md)，包含 ETag 缓存和验签。

## 许可

Apache License 2.0，见 [LICENSE](LICENSE) 与 [NOTICE](NOTICE)。
