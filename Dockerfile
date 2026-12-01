# The binary is built outside of the image build (make build), which keeps the
# build cacheable and lets one Dockerfile serve every platform.
FROM gcr.io/distroless/static-debian13:nonroot

ARG TARGETOS=linux
ARG TARGETARCH
COPY bin/${TARGETOS}_${TARGETARCH}/external-dns-rcodezero-webhook /external-dns-rcodezero-webhook

# 8888: webhook API for external-dns, 8080: health checks and metrics
EXPOSE 8888 8080
USER 65532:65532
ENTRYPOINT ["/external-dns-rcodezero-webhook"]
