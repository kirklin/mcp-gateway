# 编译控制台
FROM node:24-alpine AS console
# 无法访问 registry.npmjs.org 时，构建时添加 --build-arg NPM_REGISTRY=https://registry.npmmirror.com
ARG NPM_REGISTRY=https://registry.npmjs.org
# npm 和 pnpm 使用不同的变量名
ENV npm_config_registry=$NPM_REGISTRY pnpm_config_registry=$NPM_REGISTRY
WORKDIR /src/web/console
RUN npm install -g pnpm@12.30.1
COPY web/console/package.json web/console/pnpm-lock.yaml web/console/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/console .
COPY web/pages ../pages
RUN pnpm build

# 编译网关
FROM golang:1.27-alpine AS build
# 无法访问 proxy.golang.org 时，构建时添加 --build-arg GOPROXY=https://goproxy.cn,direct
ARG GOPROXY=https://proxy.golang.org,direct
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=console /src/web/console/dist web/console/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/gateway ./cmd/gateway && mkdir /out/data

# 运行镜像只包含可执行文件和根证书，没有 shell
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/gateway /gateway
# 保存 SNAPSHOT 文件的目录，需要允许以下用户写入
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/gateway"]
CMD ["serve"]
