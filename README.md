# torch-announce

给桌面端 / 移动端客户端用的极简公告系统。单二进制、零数据库、公告带签名。

为 [TorchLauncher](https://github.com/byzgdneo2/TorchLauncher) 写的，但不绑定它：任何需要「给已发布的客户端推送通知」的项目都能直接用。

## 它解决什么问题

客户端一旦发出去，你就没法再改它了。要告诉用户「这个版本有 bug，先别升」「今晚服务器维护」「1.6.0 已发布」，只能靠一个外挂的接口。这个接口最容易出的事不是崩，是这三件：

1. **推给了不该推的人**。给 1.6.0 用户看的升级提示，1.4.0 用户也弹一遍，等于骚扰。
2. **被改了内容**。你的客户端是开源分发的，任何人都能编译一个改版；如果公告走明文 HTTP，中间人也能塞一条「请到 xxx 下载最新版」。
3. **每次启动都全量拉一遍**。移动端流量和电都金贵。

对应的三个设计：

- **目标条件**：每条公告可以限定启动器版本区间、游戏版本、渠道。客户端把版本号带上来，服务端只回它该看到的。
- **ECDSA P-256 签名**：服务端用私钥签，客户端内置公钥验。验不过就当没收到。
- **ETag + 304**：内容没变时一个字节都不下。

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
| `DATA_DIR` | `data` | 数据目录：公告 JSON、签名私钥、上传的图片 |
| `BASE_URL` | 空 | 站点对外地址。设了之后上传接口返回绝对 URL，客户端不用自己拼 |
| `TORCH_ANNOUNCE_TOKEN` | 自动生成 | 管理接口令牌 |

## 数据

```
data/
├── announcements.json   # 公告本体，人工可读，可直接改（改完重启）
├── signing.key          # ECDSA 私钥（PEM）。换机部署要一起搬走
├── admin-token          # 管理令牌
└── media/               # 上传的图片 / GIF，文件名是内容哈希
```

只有这三个文件，备份直接 `tar` 走。**`signing.key` 丢了等于所有客户端都验签失败**，必须一起备份。

## HTTP 接口

客户端用：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/v1/feed?launcher=&mc=&channel=` | 返回 `{payload, sig}`。带 `If-None-Match` 可拿到 304 |
| GET | `/v1/pubkey` | `{alg, key}`，公钥是 base64 的 X.509 SubjectPublicKeyInfo |
| GET | `/v1/posts/{id}` | 服务端渲染好的整页 HTML，给 WebView 用 |
| GET | `/media/{name}` | 上传的图片，响应头带一年 `immutable` |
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
| POST | `/admin/api/media` | multipart `file`，≤10 MB，只收 PNG/JPEG/GIF/WebP |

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

## 安全边界

- Markdown 渲染走 goldmark 默认配置，原始 HTML 被转义，写 `<script>` 也不会执行
- 上传只认魔数，扩展名由服务端决定；SVG 明确拒收（可携带脚本）
- 媒体文件按内容哈希命名，同样内容不会存两份
- 管理接口用 Bearer 令牌，比较时是等长逐字节，不提前返回
- TLS 不在这里做：部署在反向代理 / 云应用网关后面，让它终止 HTTPS

## 部署

- 雨云云应用（RCA）：见 [deploy/rainyun-rca.md](deploy/rainyun-rca.md)
- 任何 Docker 环境：`docker-compose.yml` 里已经写好

## 客户端接入

Kotlin / Android 的完整示例见 [docs/client-kotlin.md](docs/client-kotlin.md)，包含 ETag 缓存和验签。

## 许可

Apache License 2.0，见 [LICENSE](LICENSE) 与 [NOTICE](NOTICE)。
