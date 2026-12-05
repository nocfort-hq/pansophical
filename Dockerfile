# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
#
# The ghcr.io/nocfort-hq/pansophical image (decision note 0013), built by
# GoReleaser from the release binaries: no shell, no package manager, runs
# as a non-root user. It is the image docs/sidecar.md describes.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/pansophical ${TARGETPLATFORM}/nocfort-adr /usr/local/bin/
ENV PANSOPHICAL_OUT=/recordings
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/pansophical"]
CMD ["version"]
