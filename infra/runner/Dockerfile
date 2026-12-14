# syntax=docker/dockerfile:1
#
# The CodeBuild runner image for the eks-lifecycle pipelines: the
# eks-lifecycle binary, its lifecycle.yaml, the verify scripts, and every
# tool a platform up/down needs, at pinned versions.
#
# Supply chain: every downloaded binary is verified against a pinned
# SHA-256 (from the vendor's published checksums; yq's cross-checked
# against its multi-hash `checksums` file). Bumping a version means bumping
# its checksum in the same change. Base images come from ECR Public (no
# Docker Hub rate limits).
#
# Build context: the repository root (`docker build -f infra/runner/Dockerfile .`).

FROM public.ecr.aws/docker/library/golang:1.25-bookworm AS build
# go.mod pins the exact Go version; GOTOOLCHAIN=auto fetches it (verified
# via the Go checksum database) if the base image's Go is older.
ENV GOTOOLCHAIN=auto CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -ldflags="-s -w" -o /out/eks-lifecycle ./cmd/eks-lifecycle

FROM public.ecr.aws/amazonlinux/amazonlinux:2023

ARG TERRAFORM_VERSION=1.11.4
ARG TERRAFORM_SHA256=1ce994251c00281d6845f0f268637ba50c0005657eb3cf096b92f753b42ef4dc
ARG TERRAGRUNT_VERSION=0.77.22
ARG TERRAGRUNT_SHA256=42036586250f5db53dd2460427c5df43420fa22b935998f1530181474f525386
ARG KUBECTL_VERSION=v1.32.2
ARG KUBECTL_SHA256=4f6a959dcc5b702135f8354cc7109b542a2933c46b808b248a214c1f69f817ea
ARG HELM_VERSION=v3.18.5
ARG HELM_SHA256=9879bf9c471cdecbbee5ee17cf1de1849b0ffd12871ea01f17ede6861d7134f5
ARG YQ_VERSION=v4.44.3
ARG YQ_SHA256=a2c097180dd884a8d50c956ee16a9cec070f30a7947cf4ebf87d5f36213e9ed7
# Terraform providers served from a local mirror baked into this image (see
# the provider mirror step below). These are the exact versions eks-prod's
# units resolve today: ~> 5.0 modules get aws 5.100.0, unbounded ones 6.75.0.
# A unit that needs a version not listed here fails `terraform init` with a
# clear error - bump the list (and rebuild) rather than widening the mirror.
ARG TF_PROVIDER_AWS_VERSIONS="5.100.0 6.75.0"
ARG TF_PROVIDER_HELM_VERSION=2.17.0
ARG TF_PROVIDER_KUBERNETES_VERSION=2.38.0
ARG TF_PROVIDER_RANDOM_VERSION=3.9.1

RUN dnf install -y --setopt=install_weak_deps=False \
      awscli-2 bash findutils git gzip jq tar unzip which \
    && dnf clean all && rm -rf /var/cache/dnf

# Fail the build on any checksum mismatch.
RUN set -eu; cd /tmp; \
    curl -fsSLo terraform.zip "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_amd64.zip"; \
    echo "${TERRAFORM_SHA256}  terraform.zip" | sha256sum -c -; \
    unzip -q terraform.zip terraform -d /usr/local/bin; \
    curl -fsSLo /usr/local/bin/terragrunt "https://github.com/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}/terragrunt_linux_amd64"; \
    echo "${TERRAGRUNT_SHA256}  /usr/local/bin/terragrunt" | sha256sum -c -; \
    curl -fsSLo /usr/local/bin/kubectl "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl"; \
    echo "${KUBECTL_SHA256}  /usr/local/bin/kubectl" | sha256sum -c -; \
    curl -fsSLo helm.tgz "https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz"; \
    echo "${HELM_SHA256}  helm.tgz" | sha256sum -c -; \
    tar -xzf helm.tgz --strip-components=1 -C /usr/local/bin linux-amd64/helm; \
    curl -fsSLo /usr/local/bin/yq "https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_amd64"; \
    echo "${YQ_SHA256}  /usr/local/bin/yq" | sha256sum -c -; \
    chmod 0755 /usr/local/bin/terragrunt /usr/local/bin/kubectl /usr/local/bin/yq; \
    rm -f /tmp/terraform.zip /tmp/helm.tgz

# Provider mirror. Without it every Terragrunt unit downloaded the AWS
# provider again: 92 installs (~85 s each) in one `up`, about two of the
# ~2.4 hours of combined unit time (2026-12-13). `terraform providers mirror`
# verifies each package against the registry's signed checksums. The CLI
# config below serves these providers ONLY from the mirror (no network) and
# everything else from the registry as before.
RUN set -eu; mkdir -p /opt/terraform/providers; \
    for v in ${TF_PROVIDER_AWS_VERSIONS}; do \
      d=$(mktemp -d); \
      printf 'terraform {\n  required_providers {\n    aws = { source = "hashicorp/aws", version = "%s" }\n  }\n}\n' "$v" > "$d/main.tf"; \
      terraform -chdir="$d" providers mirror -platform=linux_amd64 /opt/terraform/providers; \
      rm -rf "$d"; \
    done; \
    d=$(mktemp -d); \
    printf 'terraform {\n  required_providers {\n    helm = { source = "hashicorp/helm", version = "%s" }\n    kubernetes = { source = "hashicorp/kubernetes", version = "%s" }\n    random = { source = "hashicorp/random", version = "%s" }\n  }\n}\n' \
      "${TF_PROVIDER_HELM_VERSION}" "${TF_PROVIDER_KUBERNETES_VERSION}" "${TF_PROVIDER_RANDOM_VERSION}" > "$d/main.tf"; \
    terraform -chdir="$d" providers mirror -platform=linux_amd64 /opt/terraform/providers; \
    rm -rf "$d"
COPY infra/runner/terraformrc /etc/terraformrc

# eks-prod and hegarty/terraform are public: fetch them over HTTPS so the
# runner needs no Git credentials at all. eks-prod's module sources are
# git::ssh URLs; rewrite them transparently.
RUN git config --system url."https://github.com/".insteadOf "ssh://git@github.com/" \
 && git config --system --add url."https://github.com/".insteadOf "git@github.com:"

COPY --from=build /out/eks-lifecycle /usr/local/bin/eks-lifecycle
COPY lifecycle.yaml /opt/eks-lifecycle/lifecycle.yaml
COPY infra/runner/scripts/ /opt/eks-lifecycle/scripts/
# Smoke-test every tool at build time: a broken download fails the image
# build, not a 3am pipeline run.
RUN chmod 0755 /opt/eks-lifecycle/scripts/*.sh \
 && terraform version && terragrunt --version && kubectl version --client \
 && helm version --short && yq --version && aws --version \
 && eks-lifecycle help 2>/dev/null

ENV EKS_LIFECYCLE_CONFIG=/opt/eks-lifecycle/lifecycle.yaml \
    TF_CLI_CONFIG_FILE=/etc/terraformrc \
    TF_IN_AUTOMATION=1 \
    TG_NON_INTERACTIVE=true
