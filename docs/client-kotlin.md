# 启动器接入（Kotlin / Android）

以下代码按 TorchLauncher 的技术栈写（OkHttp + kotlinx.serialization + MMKV + Compose）。换成项目里现有的 HTTP 客户端也行，只要保住三件事：**验签、ETag、验签失败绝不覆盖缓存**。

## 1. 先把公钥固化进客户端

服务端 `GET /v1/pubkey` 拿一次，把 `key` 的值抄成常量。不要运行时去拉公钥——那样中间人换掉公钥就等于换掉了整套签名。

```kotlin
object AnnounceConfig {
    const val BASE_URL = "https://announce.example.com"
    const val PUBLIC_KEY_B64 = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE..."
    const val LAUNCHER_VERSION = BuildConfig.VERSION_NAME
    const val CHANNEL = "stable"
}
```

`BuildConfig.VERSION_NAME` 建议和发版 tag 对齐，公告的目标条件靠它匹配。

## 2. 数据结构

```kotlin
@Serializable
private data class FeedDto(val payload: String, val sig: String)

@Serializable
data class AnnouncePayload(val v: Int, val items: List<AnnounceItem>)

@Serializable
data class AnnounceItem(
    val id: String,
    val title: String,
    val body: String,
    val format: String = "plain",      // plain | markdown
    val level: String = "info",        // info | warning | critical
    val pinned: Boolean = false,
    val dismissible: Boolean = true,
    val media: List<AnnounceMedia> = emptyList(),
    val attachments: List<AnnounceAttachment> = emptyList(),
    @SerialName("doc_url") val docUrl: String? = null,
    @SerialName("doc_title") val docTitle: String? = null,
    @SerialName("updated_at") val updatedAt: String = "",
)

@Serializable
data class AnnounceMedia(val url: String, val alt: String? = null, val kind: String? = null)

@Serializable
data class AnnounceAttachment(
    val name: String,
    val url: String,
    val size: Long = 0,
    val sha256: String? = null,
)
```

## 3. 拉取 + 验签

```kotlin
object AnnounceService {

    private val json = Json { ignoreUnknownKeys = true }

    /**
     * 返回 null 表示"没变化"或"验签没过"，调用方应当继续用缓存。
     * 这里刻意不抛异常：公告拉不到不该影响启动游戏。
     */
    suspend fun fetch(mcVersion: String?): List<AnnounceItem>? = withContext(Dispatchers.IO) {
        val etag = AppGraph.settings.announceEtag

        val req = Request.Builder()
            .url(
                "${AnnounceConfig.BASE_URL}/v1/feed" +
                    "?launcher=${AnnounceConfig.LAUNCHER_VERSION}" +
                    "&channel=${AnnounceConfig.CHANNEL}" +
                    (mcVersion?.let { "&mc=$it" } ?: "")
            )
            .apply { if (!etag.isNullOrEmpty()) header("If-None-Match", etag) }
            .build()

        runCatching {
            AppGraph.http.newCall(req).execute().use { res ->
                if (res.code == 304) return@withContext null
                if (!res.isSuccessful) return@withContext null

                val newEtag = res.header("ETag")
                val feed = json.decodeFromString<FeedDto>(res.body!!.string())

                // 关键顺序：先解码 base64 拿原始字节 → 验签 → 才允许解析 JSON。
                val raw = Base64.getDecoder().decode(feed.payload)
                if (!verify(raw, feed.sig)) {
                    // 验签失败：保留旧缓存和旧 ETag，宁可显示旧公告
                    return@withContext null
                }

                val payload = json.decodeFromString<AnnouncePayload>(String(raw, Charsets.UTF_8))
                newEtag?.let { AppGraph.settings.announceEtag = it }
                AppGraph.settings.announceCache = String(raw, Charsets.UTF_8)
                payload.items
            }
        }.getOrNull()
    }

    private fun verify(payload: ByteArray, sigB64: String): Boolean = runCatching {
        val pub = KeyFactory.getInstance("EC")
            .generatePublic(X509EncodedKeySpec(Base64.getDecoder().decode(AnnounceConfig.PUBLIC_KEY_B64)))
        Signature.getInstance("SHA256withECDSA").run {
            initVerify(pub)
            update(payload)
            verify(Base64.getDecoder().decode(sigB64))
        }
    }.getOrDefault(false)

    /** 启动时先给缓存，网络回来再覆盖——没网也能看到上次的公告。 */
    fun cached(): List<AnnounceItem> = runCatching {
        AppGraph.settings.announceCache
            ?.let { json.decodeFromString<AnnouncePayload>(it).items }
    }.getOrNull().orEmpty()
}
```

`AppGraph.settings` 里加两个字段（和现有 `legalAgreedVersion` 一样的写法）：

```kotlin
var announceEtag: String?
var announceCache: String?
```

## 4. 展示

```kotlin
@Composable
fun AnnounceList(items: List<AnnounceItem>, onOpen: (AnnounceItem) -> Unit) {
    LazyColumn {
        items(items, key = { it.id }) { item ->
            Column(Modifier.clickable { onOpen(item) }.padding(16.dp)) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    if (item.pinned) Text("置顶", fontSize = 11.sp, color = MaterialTheme.colorScheme.primary)
                    Spacer(Modifier.width(6.dp))
                    Text(item.title, fontWeight = FontWeight.Medium)
                }
                Text(
                    text = if (item.format == "plain") item.body
                    else item.body.replace(Regex("[#*`>\\[\\]]"), ""),
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                    fontSize = 13.sp,
                )
                item.media.firstOrNull()?.let { m ->
                    AsyncImage(model = m.url, contentDescription = m.alt, modifier = Modifier.fillMaxWidth())
                }
            }
        }
    }
}
```

三种正文的处理建议：

| format | 做法 |
|---|---|
| `plain` | 直接 `Text(body)`，换行已经在 body 里 |
| `markdown` | 推荐 WebView 加载 `${BASE_URL}/v1/posts/${item.id}`，服务端已渲染好，GIF 和表格都正常 |
| `markdown`（想原生） | 接 `com.mikepenz:multiplatform-markdown-renderer`，图片用 Coil 的 `AsyncImage` |

WebView 那条约 8 行：

```kotlin
AndroidView(
    factory = { ctx ->
        WebView(ctx).apply {
            settings.javaScriptEnabled = false   // 不需要脚本，关掉更安全
            webViewClient = object : WebViewClient() {
                override fun shouldOverrideUrlLoading(v: WebView, req: WebResourceRequest): Boolean {
                    ctx.startActivity(Intent(Intent.ACTION_VIEW, req.url))  // 外链交给浏览器
                    return true
                }
            }
            loadUrl("${AnnounceConfig.BASE_URL}/v1/posts/${item.id}")
        }
    }
)
```

## 4.1 附件

附件和图片是两回事：图片要显示，附件要下载。`url` 在 `BASE_URL=auto` 时是绝对地址，在空值模式下是 `/files/...` 相对路径——**客户端必须能处理两种情况**，否则换一次部署方式就断：

```kotlin
fun absolute(url: String): String =
    if (url.startsWith("http://") || url.startsWith("https://")) url
    else AnnounceConfig.BASE_URL.trimEnd('/') + url
```

原生列表里每个附件一行：

```kotlin
item.attachments.forEach { f ->
    Row(
        Modifier.fillMaxWidth().padding(vertical = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(Icons.Default.AttachFile, null, Modifier.size(18.dp))
        Spacer(Modifier.width(8.dp))
        Column(Modifier.weight(1f)) {
            Text(f.name, fontSize = 13.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (f.size > 0) {
                Text(formatSize(f.size), fontSize = 11.sp,
                    color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        TextButton(onClick = { download(ctx, absolute(f.url), f.name) }) { Text("下载") }
    }
}
```

下载交给系统的 `DownloadManager`，别自己用 OkHttp 存——进度、断点、通知都是它的事：

```kotlin
fun download(ctx: Context, url: String, name: String) {
    val req = DownloadManager.Request(Uri.parse(url))
        .setTitle(name)
        .setNotificationVisibility(DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED)
        .setDestinationInExternalPublicDir(Environment.DIRECTORY_DOWNLOADS, name)
    (ctx.getSystemService(Context.DOWNLOAD_SERVICE) as DownloadManager).enqueue(req)
}
```

服务端对这个地址返回的是 `Content-Disposition: attachment` + `application/octet-stream`，所以就算不拦截、直接丢给浏览器，也只会下载不会执行。但那样用户会跳出 App，体验差一截。

**走 WebView 渲染正文时**，把 `/files/` 开头的链接拦下来自己下载，其余照旧交给浏览器：

```kotlin
override fun shouldOverrideUrlLoading(v: WebView, req: WebResourceRequest): Boolean {
    val url = req.url.toString()
    val base = AnnounceConfig.BASE_URL.trimEnd('/')
    if (base.isNotEmpty() && url.startsWith("$base/files/")) {
        download(ctx, url, Uri.decode(url.substringAfterLast('/')))
        return true
    }
    ctx.startActivity(Intent(Intent.ACTION_VIEW, req.url))
    return true
}
```

`sha256` 是可选的完整性校验。文件不大、你又想确认传输没坏，下载完算一遍比一比就行；不校验也不影响功能——服务端已经按内容哈希存了，同一个文件重复上传只会落一份。

不需要在客户端做格式白名单。公告里挂什么，服务端就原样给什么，客户端只需要决定「怎么下载」，不需要决定「能不能下载」。

## 5. critical 级别怎么处理

`level == "critical"` 的公告建议做成不可取消的弹窗，且**一次启动只弹一次**（用 `updated_at` 做去重依据）：

```kotlin
val critical = items.firstOrNull { it.level == "critical" }
if (critical != null && AppGraph.settings.lastCriticalShown != critical.updatedAt) {
    AlertDialog(
        onDismissRequest = { /* 什么都不做，强制用户点按钮 */ },
        title = { Text(critical.title) },
        text = { Text(critical.body) },
        confirmButton = {
            TextButton(onClick = {
                AppGraph.settings.lastCriticalShown = critical.updatedAt
            }) { Text("我知道了") }
        },
    )
}
```

## 6. 什么时候拉

- `MainActivity.onCreate` 之后异步拉一次，不要阻塞首屏
- 断网、超时一律静默失败，用缓存
- 不建议每次切前台都拉：`Cache-Control: max-age=300` 已经够，配合 ETag 成本很低，但没必要

## 7. 联调自检

1. `curl -s $BASE/v1/feed?launcher=1.6.0 | jq -r .payload | base64 -d` —— 看服务端到底发了什么
2. 拿这条 payload 字节和 sig 在本地跑一次 `verify`，通了再谈 UI
3. 把 `PUBLIC_KEY_B64` 故意改一位，确认客户端**显示缓存而不是空白**——这是最容易写错的地方
