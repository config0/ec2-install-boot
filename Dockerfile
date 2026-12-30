# Stage 0, the memory OS with the controller ec2-install-boot, and stage 1, a small memory OS made
# from a boot image of the target system.
#
#   --target os         stage 0 as an OCI image. An operator adds an own agent on top of it.
#   --target disk       vmlinuz, initrd.img and disk.raw made from "os", pushed as the tag "disk"
#   --target boot       the same files and the CLI
#   --target cli-bin    the CLI alone, for a local export to out/ec2-install-boot
#   --target cli-image  the CLI alone, for operators, pushed as the tag "cli"
#   --target stage1     stage 1 made from the boot image STAGE1_BASE: /stage1-vmlinuz,
#                       /stage1-initrd.img and /stage1.sha256. Its kernel is that of STAGE1_BASE.
#   --target unit       tests disk selection and the full and stage 1 Go builds

ARG STAGE1_BASE=docker.io/config0/ec2-boot-image-ubuntu
ARG PACK_OS=os

# CI carries the Go compiler cache between runners. Both steps use the same
# BuildKit cache mount as the builds below. Transfer one file to the runner.
FROM golang:1.27 AS cache-import
RUN --mount=type=bind,source=go-build.tar,target=/go-build.tar --mount=type=cache,target=/root/.cache/go-build \
    tar -xf /go-build.tar -C /root/.cache/go-build

FROM golang:1.27 AS cache-export
RUN --mount=type=cache,target=/root/.cache/go-build \
    tar -cf /go-build.tar -C /root/.cache/go-build .

FROM scratch AS go-cache
COPY --from=cache-export /go-build.tar /go-build.tar

FROM golang:1.27 AS source
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY ui/static/ ui/static/

# The README is here for the test that compares its usage block with --help.
FROM source AS unit-full
COPY README.md ./
COPY test/fakeaws/ test/fakeaws/
COPY test/fake/ test/fake/
RUN --mount=type=cache,target=/root/.cache/go-build ! gofmt -l . | grep . && go vet ./... && go test ./... && touch /ok

# The stage 1 build is on the path of every boot: it must not link what only stage 0 and the operator use.
FROM source AS unit-stage1
RUN --mount=type=cache,target=/root/.cache/go-build \
    go vet -tags stage1 . && go test -tags stage1 . \
 && go list -deps -tags stage1 . > /tmp/deps \
 && ! grep -E 'aws-sdk-go-v2/service/(ec2|ssm|ecr)$|go-containerregistry' /tmp/deps \
 && touch /ok

# Use stub block devices only, independent of the Go tests.
FROM golang:1.27 AS unit-disks
WORKDIR /src
COPY stage0/rootfs/usr/local/lib/ec2-install-boot/disks.sh stage0/rootfs/usr/local/lib/ec2-install-boot/
COPY test/disks.sh test/
COPY rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh rootfs/usr/local/lib/ec2-install-boot/
COPY stage0/rootfs/usr/local/lib/ec2-install-boot/install-disk.sh stage0/rootfs/usr/local/lib/ec2-install-boot/
COPY stage0/rootfs/usr/local/lib/ec2-install-boot/stage0.sh stage0/rootfs/usr/local/lib/ec2-install-boot/
COPY stage1/rootfs/usr/local/lib/ec2-install-boot/stage1.sh stage1/rootfs/usr/local/lib/ec2-install-boot/
COPY test/start-os.sh test/stage1-route.sh test/disk-assertions.sh test/boot-disk.sh test/install-disk.sh test/preflight.sh test/complete-request.sh test/install-builtin.sh test/run-installs.sh test/memory-action.sh test/
USER 65534:65534
RUN bash test/disks.sh && bash test/boot-disk.sh && bash test/install-disk.sh && bash test/preflight.sh \
 && bash test/complete-request.sh && bash test/install-builtin.sh && bash test/run-installs.sh && bash test/memory-action.sh \
 && bash test/stage1-route.sh && bash test/start-os.sh && touch /tmp/ok

# The unit tests run side by side.
FROM scratch AS unit
COPY --from=unit-full /ok /ok-full
COPY --from=unit-stage1 /ok /ok-stage1
COPY --from=unit-disks /tmp/ok /ok-disks

# COMMIT is what "version" and the status from stage 0 say.
FROM source AS cli
ARG COMMIT=unknown
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$COMMIT" -o /ec2-install-boot .

FROM scratch AS cli-bin
COPY --from=cli /ec2-install-boot /ec2-install-boot

FROM source AS cli-others
ARG COMMIT=unknown
RUN --mount=type=cache,target=/root/.cache/go-build \
    for p in linux-arm64 darwin-arm64; do \
      CGO_ENABLED=0 GOOS=${p%-*} GOARCH=${p#*-} go build -trimpath -ldflags="-s -w -X main.version=$COMMIT" \
        -o /out/ec2-install-boot-$p . || exit 1; done

# The CA bundle is for the calls to AWS and to the registries.
FROM scratch AS cli-image
LABEL org.opencontainers.image.source=https://github.com/config0/ec2-install-boot
COPY --from=source /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=cli /ec2-install-boot /
COPY --from=cli-others /out/ /
ENTRYPOINT ["/ec2-install-boot"]

# Only "self show": no install code, no registry client, no operator commands.
FROM source AS cli-stage1
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -tags stage1 -trimpath -ldflags='-s -w' -o /ec2-install-boot .

FROM docker.io/config0/ec2-memory-os AS os
LABEL org.opencontainers.image.source=https://github.com/config0/ec2-install-boot
RUN apt-get update \
 && apt-get install -y --no-install-recommends nvme-cli \
 && rm -rf /var/lib/apt/lists/*
COPY --from=cli /ec2-install-boot /usr/local/bin/
COPY rootfs/ /
COPY stage0/rootfs/ /
RUN systemctl enable ec2-install-boot

# CI packs the local image it will publish. Local builds use the os stage directly.
FROM ${PACK_OS} AS pack-source
FROM docker.io/config0/ec2-memory-os:pack AS packed
RUN --mount=type=bind,from=pack-source,target=/os pack /os /out

FROM scratch AS disk
COPY --from=packed /out/ /

FROM disk AS boot
COPY --from=cli /ec2-install-boot /

FROM ${STAGE1_BASE} AS stage1-os
COPY --from=cli-stage1 /ec2-install-boot /usr/local/bin/
COPY rootfs/ /
COPY stage1/rootfs/ /
RUN --mount=type=bind,source=stage1/slim.sh,target=/slim.sh sh /slim.sh

# The pack image has cpio and zstd. The initramfs holds the whole root filesystem except /boot.
FROM docker.io/config0/ec2-memory-os:pack AS stage1-packed
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN --mount=type=bind,from=stage1-os,target=/os mkdir /out \
 && cp /os/boot/vmlinuz-* /out/stage1-vmlinuz \
 && cd /os && find . -path './boot/*' -prune -o -print | cpio -o -H newc --quiet | zstd -19 -T0 > /out/stage1-initrd.img \
 && cd /out && sha256sum stage1-vmlinuz stage1-initrd.img > stage1.sha256 \
 && ls -l /out

FROM scratch AS stage1
COPY --from=stage1-packed /out/ /
