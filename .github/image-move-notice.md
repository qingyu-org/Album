> [!IMPORTANT]
> **The container image has moved.**
>
> Memora is now published from `qingyu-org/Album`. Pull the image from
> **`ghcr.io/qingyu-org/album`** from this release on. The old address,
> `ghcr.io/liushen-fork/memora`, no longer receives updates.
>
> Update every `docker run`, Compose file and Kubernetes manifest that names the
> old image before upgrading. The data volume (`/app/data`) is unchanged, so an
> existing deployment only needs the image reference replaced.

> [!IMPORTANT]
> **容器镜像地址已变更。**
>
> Memora 现在从 `qingyu-org/Album` 发布。请从本次发布开始改用
> **`ghcr.io/qingyu-org/album`** 拉取镜像；旧地址
> `ghcr.io/liushen-fork/memora` 不再接收更新。
>
> 升级前请修改所有 `docker run`、Compose 文件和 Kubernetes 清单里的旧镜像名。
> 数据卷（`/app/data`）没有变化，已有部署只需要替换镜像地址。
