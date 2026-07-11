#!/bin/bash

# HeadCNI 多架构镜像构建脚本
# 直接构建 linux/amd64 + linux/arm64 并推送为同一个镜像 tag（多架构 manifest）
# 例如: binrc/headcni:1.0.7 同时包含 amd64 和 arm64 两个架构

set -e

# 配置
REGISTRY="${REGISTRY:-docker.io}"
NAMESPACE="${NAMESPACE:-binrc}"
IMAGE_NAME="${IMAGE_NAME:-headcni}"
IMAGE_TAG="${IMAGE_TAG:-latest}"
DOCKERFILE="${DOCKERFILE:-Dockerfile}"

# 支持的平台（一次构建，产出同一个 tag 的多架构镜像）
PLATFORMS="linux/amd64,linux/arm64"

# 颜色输出
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m'

log_info()  { echo -e "${GREEN}[INFO]${NC} $1"; }
log_warn()  { echo -e "${YELLOW}[WARN]${NC} $1"; }
log_error() { echo -e "${RED}[ERROR]${NC} $1"; }
log_step()  { echo -e "${BLUE}[STEP]${NC} $1"; }

# 检查依赖
check_dependencies() {
    log_step "检查依赖..."

    if ! command -v docker &> /dev/null; then
        log_error "Docker 未安装"
        exit 1
    fi

    if ! docker buildx version &> /dev/null; then
        log_error "Docker Buildx 未安装"
        exit 1
    fi

    if [ ! -f "$DOCKERFILE" ]; then
        log_error "找不到 Dockerfile: $DOCKERFILE (请在 headcni 项目根目录下运行本脚本)"
        exit 1
    fi

    log_info "依赖检查通过"
}

# 设置多架构构建器
setup_builder() {
    log_step "设置多架构构建器..."

    # 安装 QEMU，支持跨架构构建
    if ! docker run --privileged --rm tonistiigi/binfmt --install all >/dev/null 2>&1; then
        log_warn "安装 QEMU (binfmt) 失败，可能已安装或环境不支持，继续尝试构建"
    else
        log_info "QEMU 已安装，支持跨架构构建"
    fi

    if docker buildx ls | grep -q "multi-builder"; then
        log_info "使用已有的 multi-builder"
        docker buildx use multi-builder
    else
        log_info "创建新的 multi-builder"
        docker buildx create --name multi-builder --driver docker-container --use
    fi

    docker buildx inspect --bootstrap
    log_info "Builder 已就绪"
}

# 一次性构建并推送多架构镜像（同一个 tag 下同时包含 amd64/arm64）
build_and_push() {
    local full_image="${REGISTRY}/${NAMESPACE}/${IMAGE_NAME}:${IMAGE_TAG}"

    log_step "构建并推送多架构镜像: ${full_image}"
    log_info "平台: ${PLATFORMS}"
    log_info "Dockerfile: ${DOCKERFILE}"

    # 构建参数
    local build_args=""
    if [ -n "${HTTP_PROXY:-}" ]; then
        build_args="--build-arg HTTP_PROXY=${HTTP_PROXY}"
        log_info "使用 HTTP 代理: ${HTTP_PROXY}"
    fi
    if [ -n "${HTTPS_PROXY:-}" ]; then
        build_args="${build_args} --build-arg HTTPS_PROXY=${HTTPS_PROXY}"
        log_info "使用 HTTPS 代理: ${HTTPS_PROXY}"
    fi

    docker buildx build \
        --platform "${PLATFORMS}" \
        --tag "${full_image}" \
        --file "${DOCKERFILE}" \
        ${build_args} \
        --push \
        --progress=plain \
        .

    log_info "✓ 多架构镜像构建并推送完成: ${full_image}"
}

# 验证镜像 manifest 中包含所有目标架构
verify_image() {
    local full_image="${REGISTRY}/${NAMESPACE}/${IMAGE_NAME}:${IMAGE_TAG}"

    log_step "验证多架构镜像..."

    if ! docker buildx imagetools inspect "${full_image}" > /tmp/headcni_manifest_check.txt 2>&1; then
        log_error "镜像验证失败: ${full_image}"
        cat /tmp/headcni_manifest_check.txt
        rm -f /tmp/headcni_manifest_check.txt
        exit 1
    fi

    log_info "✓ Manifest 验证通过: ${full_image}"
    log_info "包含的平台:"
    grep -E "Platform:" /tmp/headcni_manifest_check.txt | sed 's/^/  /'
    rm -f /tmp/headcni_manifest_check.txt
}

# 显示帮助信息
show_help() {
    cat << EOF
HeadCNI 多架构镜像构建脚本

用法: $0 [选项]

选项:
    -h, --help       显示此帮助信息
    -r, --registry   指定 Docker 注册表 (默认: docker.io)
    -n, --namespace  指定命名空间 (默认: binrc)
    -i, --image      指定镜像名称 (默认: headcni)
    -t, --tag        指定镜像标签 (默认: latest)
    -f, --file       指定 Dockerfile 路径 (默认: Dockerfile)

环境变量:
    REGISTRY, NAMESPACE, IMAGE_NAME, IMAGE_TAG, DOCKERFILE 同上

示例:
    IMAGE_TAG=1.0.7 $0
    $0 -t 1.0.7
    结果: 推送 binrc/headcni:1.0.7 一个 tag，同时包含 linux/amd64 与 linux/arm64 两个架构

EOF
}

main() {
    while [[ $# -gt 0 ]]; do
        case $1 in
            -h|--help) show_help; exit 0 ;;
            -r|--registry) REGISTRY="$2"; shift 2 ;;
            -n|--namespace) NAMESPACE="$2"; shift 2 ;;
            -i|--image) IMAGE_NAME="$2"; shift 2 ;;
            -t|--tag) IMAGE_TAG="$2"; shift 2 ;;
            -f|--file) DOCKERFILE="$2"; shift 2 ;;
            *)
                log_error "未知参数: $1"
                show_help
                exit 1
                ;;
        esac
    done

    log_step "开始 HeadCNI 多架构镜像构建流程"
    log_info "注册表: $REGISTRY"
    log_info "命名空间: $NAMESPACE"
    log_info "镜像名称: $IMAGE_NAME"
    log_info "镜像标签: $IMAGE_TAG"
    log_info "目标平台: $PLATFORMS"

    check_dependencies
    setup_builder
    build_and_push
    verify_image

    log_info "✓ 构建流程完成"
    log_info "镜像: ${REGISTRY}/${NAMESPACE}/${IMAGE_NAME}:${IMAGE_TAG}"
}

main "$@"
