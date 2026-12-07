#!/bin/sh
# DERP server entrypoint (mesh-capable), env contract compatible with the
# previous ghcr.io/slchris/derp-server image.
exec /app/derper \
    -hostname="${DERP_DOMAIN}" \
    -certmode="${DERP_CERT_MODE}" \
    -certdir="${DERP_CERT_DIR}" \
    -a="${DERP_ADDR}" \
    -stun="${DERP_STUN}" \
    -stun-port="${DERP_STUN_PORT}" \
    -http-port="${DERP_HTTP_PORT}" \
    -verify-clients="${DERP_VERIFY_CLIENTS}" \
    ${DERP_MESH_WITH:+-mesh-with="${DERP_MESH_WITH}"} \
    ${DERP_MESH_PSK_FILE:+-mesh-psk-file="${DERP_MESH_PSK_FILE}"}
