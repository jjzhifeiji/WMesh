#!/usr/bin/env bash
# 按种类打软件更新包：服务镜像含 linux/amd64 与 linux/arm64，或打 APK；不含 db / oss / alloy。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="${ROOT}/dist"
COMPOSE="${COMPOSE:-docker compose}"
DO_TEST=0
DO_PULL=0
DO_BUMP=1
DO_PUBLISH=0
KINDS=()
BACKUP_DIR=""
# 厂包带的 WAN CA：默认取 global/tls/ca.pem；没有就按 --wan-host 现生成。--no-tls 打明文包。
WAN_TLS_DIR="${WAN_TLS_DIR:-}"
WAN_HOSTS=()
DO_TLS=1
PACK_CA=""
# 一份服务包打这两个 Linux 架构；Windows 用 Docker Desktop 的 Linux 引擎跑。
PACK_PLATFORMS="${PACK_PLATFORMS:-linux/amd64 linux/arm64}"

usage() {
  cat <<'EOF'
用法: scripts/pack.sh [种类...] [选项]

种类（可多选；省略则打全部）:
  all                 云端服务 + 厂服务 + 客户端
  wan_service         WAN app 镜像 tar.gz
  factory_service     厂 app 镜像 tar.gz
  client_apk          Android APK

选项:
  --out DIR           输出目录，默认仓库根 dist/
  --test              打包前跑对应工程测试
  --pull              构建镜像时拉取新的基础镜像
  --no-bump           不改版本，按源码现有号打包
  --publish           打完直接免登录发布到云端（scripts/publish.py，同管理端选文件夹上传）
  --wan-tls DIR       WAN 证书目录，默认仓库根 global/tls（不入库）
  --wan-host HOST     目录里还没有 CA 时，按这些地址现生成 CA 和 WAN 证书；可写多次
                      （WAN 对厂可见的 IP 或域名；同机部署再加 host.docker.internal）
  --no-tls            厂包不带 WAN CA，厂端照 .env 原样连 WAN
  -h, --help

每次打包把该种类版本号 +1、版本名末位 +1，并写回源码（服务端与前端对齐）。
构建失败会改回。服务包同一 tar 含 linux/amd64 与 linux/arm64；
Linux 和 Windows（Docker Linux 引擎）按本机架构选用。文件名:
  dist/<kind>-v<version>-<versionName>.tar.gz|apk
  同名 .json 记种类、版本、SHA-256、platforms，供上传。
厂包默认带 WAN 的 CA 公钥，厂端更新后自动改连 WAN 的 TLS 端口；
WAN 的服务端证书和私钥不进任何包，第一次生成后按提示在 WAN 宿主机配一次。
EOF
}

die() { echo "pack: $*" >&2; exit 1; }

need_cmd() { command -v "$1" >/dev/null 2>&1 || die "需要命令 $1"; }

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# 读 Go release.Code（不读 WebCode）。
parse_go_code() {
  local v
  v="$(sed -nE 's/^[[:space:]]*Code[[:space:]]+int64[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$1" | head -n1)"
  [[ -n "$v" ]] || die "读不到 Code：$1"
  printf '%s' "$v"
}

# 读 Go release.Name（不读 WebName）。
parse_go_name() {
  local v
  v="$(sed -nE 's/^[[:space:]]*Name[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$1" | head -n1)"
  [[ -n "$v" ]] || die "读不到 Name：$1"
  printf '%s' "$v"
}

parse_gradle_code() {
  local v
  v="$(sed -nE 's/^[[:space:]]*versionCode[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$1" | head -n1)"
  [[ -n "$v" ]] || die "读不到 versionCode：$1"
  printf '%s' "$v"
}

parse_gradle_name() {
  local v
  v="$(sed -nE 's/^[[:space:]]*versionName[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$1" | head -n1)"
  [[ -n "$v" ]] || die "读不到 versionName：$1"
  printf '%s' "$v"
}

# 打包失败时把已改的版本文件改回。
restore_backup() {
  [[ -n "${BACKUP_DIR:-}" && -d "$BACKUP_DIR" ]] || return 0
  local rel
  while IFS= read -r rel; do
    [[ -n "$rel" ]] || continue
    cp "$BACKUP_DIR/$rel" "$ROOT/$rel"
  done <"$BACKUP_DIR/manifest.txt"
  echo "pack: 打包失败，版本已改回" >&2
}

clear_backup() {
  [[ -n "${BACKUP_DIR:-}" && -d "$BACKUP_DIR" ]] && rm -rf "$BACKUP_DIR"
  BACKUP_DIR=""
}

on_exit() {
  local ec=$?
  trap - EXIT
  if [[ $ec -ne 0 ]]; then
    restore_backup
  fi
  drop_pack_ca
  clear_backup
  exit "$ec"
}
trap on_exit EXIT

# 删掉临时放进厂构建目录的 CA，免得开发构建也带上。
drop_pack_ca() {
  [[ -n "${PACK_CA:-}" ]] && rm -f "$PACK_CA"
  PACK_CA=""
}

# 把 WAN CA 放进厂构建目录；目录里没有 CA 就按 --wan-host 生成，并提示 WAN 端一次性配置。
stage_pack_ca() {
  local dir="${WAN_TLS_DIR:-${ROOT}/global/tls}"
  if [[ ! -f "${dir}/ca.pem" ]]; then
    [[ ${#WAN_HOSTS[@]} -gt 0 ]] || die "${dir}/ca.pem 不存在：第一次打包用 --wan-host <WAN地址> 生成证书，或 --no-tls 打明文包"
    echo ">> 生成 WAN 证书：${dir}（${WAN_HOSTS[*]}）"
    "${ROOT}/scripts/gen-wan-tls.sh" "$dir" "${WAN_HOSTS[@]}"
    cat <<EOF
>> WAN 宿主机一次性配置（私钥不进包）：
   1. 把 ${dir}/wan/ 拷到 WAN 宿主机，如 /opt/wmesh/global/tls/wan
   2. 在 WAN 上：chown 10001:10001 server.key && chmod 0400 server.key
   3. WAN 的 .env 加：
        WMESH_TLS_DIR=/opt/wmesh/global/tls/wan
        WMESH_TLS_CERT_FILE=/etc/wmesh/tls/server.pem
        WMESH_TLS_KEY_FILE=/etc/wmesh/tls/server.key
      再 docker compose up -d app；放行 52443、52883 端口
   4. ${dir}/ca.key 移走离线保存；续签用 scripts/gen-wan-tls.sh --renew
   WAN 开好 TLS 后再发厂包，厂端更新后自动改连 TLS。
EOF
  fi
  openssl x509 -in "${dir}/ca.pem" -noout >/dev/null 2>&1 || die "${dir}/ca.pem 不是证书"
  PACK_CA="${ROOT}/factory/pack-ca/wan-ca.pem"
  cp "${dir}/ca.pem" "$PACK_CA"
  echo ">> 厂包带 WAN CA：$(openssl x509 -in "$PACK_CA" -noout -subject -enddate | tr '\n' ' ')"
}

# 备份即将改写的版本文件。
backup_files() {
  clear_backup
  BACKUP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/wmesh-pack.XXXXXX")"
  : >"$BACKUP_DIR/manifest.txt"
  local f rel
  for f in "$@"; do
    [[ -f "$f" ]] || die "找不到 $f"
    rel="${f#"$ROOT"/}"
    mkdir -p "$BACKUP_DIR/$(dirname "$rel")"
    cp "$f" "$BACKUP_DIR/$rel"
    printf '%s\n' "$rel" >>"$BACKUP_DIR/manifest.txt"
  done
}

# 该种类版本号 +1、版本名末位 +1；打印「code name」。
bump_kind() {
  python3 - "$ROOT" "$1" <<'PY'
import re, sys
from pathlib import Path

root = Path(sys.argv[1])
kind = sys.argv[2]


def bump_name(name: str) -> str:
    parts = name.split(".")
    if parts and parts[-1].isdigit():
        parts[-1] = str(int(parts[-1]) + 1)
        return ".".join(parts)
    return name + ".1"


def sub_count(text, pat, repl):
    out, n = re.subn(pat, repl, text, count=1, flags=re.M)
    if n != 1:
        raise SystemExit(f"pack: 改不到版本字段：{pat}")
    return out


def bump_go(path: Path, web: bool) -> tuple[int, str]:
    text = path.read_text(encoding="utf-8")
    m = re.search(r"^(\s*Code\s+int64\s*=\s*)(\d+)", text, re.M)
    if not m:
        raise SystemExit(f"pack: 读不到 Code：{path}")
    code = int(m.group(2)) + 1
    text = sub_count(text, r"^(\s*Code\s+int64\s*=\s*)\d+", rf"\g<1>{code}")
    m = re.search(r'^(\s*Name\s*=\s*")([^"]+)"', text, re.M)
    if not m:
        raise SystemExit(f"pack: 读不到 Name：{path}")
    name = bump_name(m.group(2))
    text = sub_count(text, r'^(\s*Name\s*=\s*")[^"]+(")', rf"\g<1>{name}\2")
    if web:
        text = sub_count(text, r"^(\s*WebCode\s+int64\s*=\s*)\d+", rf"\g<1>{code}")
        text = sub_count(text, r'^(\s*WebName\s*=\s*")[^"]+(")', rf"\g<1>{name}\2")
    path.write_text(text, encoding="utf-8")
    return code, name


def bump_ts(path: Path, code: int, name: str) -> None:
    text = path.read_text(encoding="utf-8")
    text = sub_count(text, r"^(export const VERSION_CODE = )\d+", rf"\g<1>{code}")
    text = sub_count(text, r'^(export const VERSION_NAME = ")[^"]+(")', rf"\g<1>{name}\2")
    path.write_text(text, encoding="utf-8")


def bump_gradle(path: Path) -> tuple[int, str]:
    text = path.read_text(encoding="utf-8")
    m = re.search(r"^(\s*versionCode\s*=\s*)(\d+)", text, re.M)
    if not m:
        raise SystemExit(f"pack: 读不到 versionCode：{path}")
    code = int(m.group(2)) + 1
    text = sub_count(text, r"^(\s*versionCode\s*=\s*)\d+", rf"\g<1>{code}")
    m = re.search(r'^(\s*versionName\s*=\s*")([^"]+)"', text, re.M)
    if not m:
        raise SystemExit(f"pack: 读不到 versionName：{path}")
    name = bump_name(m.group(2))
    text = sub_count(text, r'^(\s*versionName\s*=\s*")[^"]+(")', rf"\g<1>{name}\2")
    path.write_text(text, encoding="utf-8")
    return code, name


if kind == "wan_service":
    code, name = bump_go(root / "global/server/internal/platform/release/release.go", False)
    bump_ts(root / "global/frontend/src/shared/version.ts", code, name)
elif kind == "factory_service":
    code, name = bump_go(root / "factory/server/internal/platform/release/release.go", True)
    bump_ts(root / "factory/frontend/src/shared/version.ts", code, name)
elif kind == "client_apk":
    code, name = bump_gradle(root / "client/ShiJiaoQi-New/app/build.gradle.kts")
else:
    raise SystemExit(f"pack: 未知种类 {kind}")
print(f"{code} {name}")
PY
}

# 包旁边写上传用元数据。
write_meta() {
  local file="$1" kind="$2" version="$3" name="$4" digest="$5" platforms="${6:-}"
  python3 - "$file" "$kind" "$version" "$name" "$digest" "$platforms" <<'PY'
import json, os, sys
path, kind, version, name, digest, platforms = sys.argv[1:]
meta = {
    "kind": kind,
    "version": int(version),
    "versionName": name,
    "file": os.path.basename(path),
    "sha256": digest,
}
plats = [p for p in platforms.split(",") if p]
if plats:
    meta["platforms"] = plats
out = os.path.splitext(path)[0]
if out.endswith(".tar"):
    out = out[:-4]
out += ".json"
with open(out, "w", encoding="utf-8") as f:
    json.dump(meta, f, ensure_ascii=False, indent=2)
    f.write("\n")
print(out)
PY
}

ensure_env() {
  local dir="$1"
  if [[ ! -f "${dir}/.env" ]]; then
    cp "${dir}/.env.example" "${dir}/.env"
    echo ">> 已从 .env.example 生成 ${dir}/.env（只为构建；生产请改密码）"
  fi
}

run_compose() {
  local dir="$1"
  shift
  (
    cd "$dir"
    # COMPOSE 允许写成 docker compose 或 docker-compose
    # shellcheck disable=SC2086
    set -- ${COMPOSE} "$@"
    "$@"
  )
}

pack_app_image() {
  local kind="$1" side="$2" repo="$3"
  local rel="${ROOT}/${side}/server/internal/platform/release/release.go"
  local web="${ROOT}/${side}/frontend/src/shared/version.ts"
  [[ -f "$rel" ]] || die "找不到 ${rel}"
  local code name build_ver out tmp digest meta plat suffix tag alt plat_csv tags plats
  if [[ "$DO_BUMP" -eq 1 ]]; then
    backup_files "$rel" "$web"
    read -r code name < <(bump_kind "$kind")
    [[ -n "$code" && -n "$name" ]] || die "升版本失败"
    echo "==> ${kind}  v${code}  ${name}（已写入源码）"
  else
    code="$(parse_go_code "$rel")"
    name="$(parse_go_name "$rel")"
    echo "==> ${kind}  v${code}  ${name}（未改版本）"
  fi
  if [[ "$DO_TEST" -eq 1 ]]; then
    echo ">> make test (${side})"
    make -C "${ROOT}/${side}" test
  fi
  need_cmd docker
  docker buildx version >/dev/null 2>&1 || die "需要 docker buildx 才能交叉打 amd64/arm64"
  ensure_env "${ROOT}/${side}"
  if [[ "$kind" == factory_service && "$DO_TLS" -eq 1 ]]; then
    stage_pack_ca
  fi
  build_ver="$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)"
  echo ">> 构建 ${repo}（linux/amd64 + linux/arm64，只打 app）"
  export DOCKER_BUILDKIT=1
  tags=()
  plats=()
  for plat in ${PACK_PLATFORMS}; do
    suffix="${plat//\//-}"
    tag="${repo}:${name}-${suffix}"
    alt="${repo}:v${code}-${suffix}"
    echo ">> docker build --platform ${plat} → ${tag}"
    if [[ "$DO_PULL" -eq 1 ]]; then
      docker build --pull --provenance=false --platform "$plat" -t "$tag" -t "$alt" --build-arg "VERSION=${build_ver}" "${ROOT}/${side}"
    else
      docker build --provenance=false --platform "$plat" -t "$tag" -t "$alt" --build-arg "VERSION=${build_ver}" "${ROOT}/${side}"
    fi
    docker image inspect "$tag" >/dev/null 2>&1 || die "镜像不存在：${tag}"
    tags+=("$tag" "$alt")
    plats+=("$plat")
  done
  [[ ${#tags[@]} -gt 0 ]] || die "没有打出任何架构"
  drop_pack_ca
  mkdir -p "$OUT"
  out="${OUT}/${kind}-v${code}-${name}.tar.gz"
  tmp="${out}.tmp"
  echo ">> docker save ${tags[*]}"
  docker save "${tags[@]}" | gzip -9 >"$tmp"
  mv "$tmp" "$out"
  digest="$(sha256_file "$out")"
  plat_csv="$(IFS=,; echo "${plats[*]}")"
  meta="$(write_meta "$out" "$kind" "$code" "$name" "$digest" "$plat_csv")"
  echo ">> $(ls -lh "$out" | awk '{print $5}')  sha256=${digest}"
  echo ">> 元数据 ${meta}"
  clear_backup
}

pack_apk() {
  local root="${ROOT}/client/ShiJiaoQi-New"
  local gradle="${root}/app/build.gradle.kts"
  [[ -f "${root}/gradlew" && -f "$gradle" ]] || die "找不到 client/ShiJiaoQi-New（独立仓库，见 client/README.md）"
  local code name apk dest out digest meta
  if [[ "$DO_BUMP" -eq 1 ]]; then
    backup_files "$gradle"
    read -r code name < <(bump_kind client_apk)
    [[ -n "$code" && -n "$name" ]] || die "升版本失败"
    echo "==> client_apk  v${code}  ${name}（已写入源码）"
  else
    code="$(parse_gradle_code "$gradle")"
    name="$(parse_gradle_name "$gradle")"
    echo "==> client_apk  v${code}  ${name}（未改版本）"
  fi
  if [[ "$DO_TEST" -eq 1 ]]; then
    echo ">> gradlew check"
    (cd "$root" && ./gradlew --no-daemon check)
  fi
  echo ">> gradlew assembleRelease"
  (cd "$root" && ./gradlew --no-daemon :app:assembleRelease)
  apk="$(find "${root}/app/build/outputs/apk/release" -name '*.apk' ! -name '*unsigned*' 2>/dev/null | head -n1)"
  [[ -n "$apk" && -f "$apk" ]] || die "没有 release APK：${root}/app/build/outputs/apk/release"
  mkdir -p "$OUT"
  dest="${OUT}/client_apk-v${code}-${name}.apk"
  cp "$apk" "$dest"
  # 正式包开了混淆：同版本的映射文件留一份在包旁边，崩溃事件里的类名、方法名靠它还原。发布脚本只认 .json 和它指的包，不会把它传上去。
  mapping="${root}/app/build/outputs/mapping/release/mapping.txt"
  if [[ -f "$mapping" ]]; then
    cp "$mapping" "${OUT}/client_apk-v${code}-${name}.mapping.txt"
    echo ">> 混淆映射 ${OUT}/client_apk-v${code}-${name}.mapping.txt"
  else
    echo ">> 没找到混淆映射（${mapping}），这一版的崩溃栈还原不了"
  fi
  digest="$(sha256_file "$dest")"
  meta="$(write_meta "$dest" "client_apk" "$code" "$name" "$digest")"
  echo ">> $(ls -lh "$dest" | awk '{print $5}')  sha256=${digest}"
  echo ">> 元数据 ${meta}"
  clear_backup
}

normalize_kind() {
  case "$1" in
    all) echo all ;;
    wan_service | wan | global) echo wan_service ;;
    factory_service | factory) echo factory_service ;;
    client_apk | client | apk) echo client_apk ;;
    *) die "未知种类：$1（wan_service / factory_service / client_apk / all）" ;;
  esac
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    -h | --help)
      usage
      exit 0
      ;;
    --out)
      [[ $# -ge 2 ]] || die "--out 需要目录"
      OUT="$2"
      shift 2
      ;;
    --test)
      DO_TEST=1
      shift
      ;;
    --pull)
      DO_PULL=1
      shift
      ;;
    --no-bump)
      DO_BUMP=0
      shift
      ;;
    --publish)
      DO_PUBLISH=1
      shift
      ;;
    --wan-tls)
      [[ $# -ge 2 ]] || die "--wan-tls 需要目录"
      WAN_TLS_DIR="$2"
      shift 2
      ;;
    --wan-host)
      [[ $# -ge 2 ]] || die "--wan-host 需要地址"
      WAN_HOSTS+=("$2")
      shift 2
      ;;
    --no-tls)
      DO_TLS=0
      shift
      ;;
    --)
      shift
      break
      ;;
    -*)
      die "未知选项 $1"
      ;;
    *)
      KINDS+=("$(normalize_kind "$1")")
      shift
      ;;
  esac
done

if [[ ${#KINDS[@]} -eq 0 ]]; then
  KINDS=(all)
fi

SELECTED=()
for k in "${KINDS[@]}"; do
  if [[ "$k" == all ]]; then
    SELECTED=(wan_service factory_service client_apk)
    break
  fi
  SELECTED+=("$k")
done

# 去重且保持 wan → factory → apk 顺序
FINAL=()
for want in wan_service factory_service client_apk; do
  for k in "${SELECTED[@]}"; do
    if [[ "$k" == "$want" ]]; then
      FINAL+=("$want")
      break
    fi
  done
done
[[ ${#FINAL[@]} -gt 0 ]] || die "没有要打的包"

mkdir -p "$OUT"
echo "输出目录：${OUT}"

for k in "${FINAL[@]}"; do
  case "$k" in
    wan_service) pack_app_image wan_service global wmesh-global-app ;;
    factory_service) pack_app_image factory_service factory wmesh-factory-app ;;
    client_apk) pack_apk ;;
  esac
done

echo "==> 完成"
ls -lh "${OUT}"/wan_service-* "${OUT}"/factory_service-* "${OUT}"/client_apk-* 2>/dev/null || true

if [[ "$DO_PUBLISH" == 1 ]]; then
  echo "==> 发布到云端"
  python3 "${ROOT}/scripts/publish.py" "${OUT}"
fi
