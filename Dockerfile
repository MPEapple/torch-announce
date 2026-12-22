FROM golang:1.23-alpine AS build
# 国内构建时用 --build-arg GOPROXY=https://goproxy.cn,direct 覆盖，避免卡在 proxy.golang.org
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/torch-announce .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/torch-announce /usr/local/bin/torch-announce
ENV DATA_DIR=/data \
    ADDR=:8080
VOLUME ["/data"]
EXPOSE 8080
# 容器编排靠这个判断进程是不是真的还能服务，进程活着但 store 卡死时也能被发现。
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1
# 云应用的持久卷挂载后属主通常是 root，这里保持 root 运行以免写不进 /data。
# 若自己控制卷权限，可加 USER 65534:65534。
ENTRYPOINT ["torch-announce"]
