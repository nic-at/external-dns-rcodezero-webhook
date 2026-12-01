# Sourced by the scripts that need to know whether they run inside a Docker
# sandbox (sbx, https://docs.docker.com/ai/sandboxes/).
#
# There, and only there, all egress goes through a TLS-intercepting proxy, so
# whatever talks to the outside has to trust the CA of that proxy. The sandbox
# announces itself with IS_SANDBOX=1 and hands out the CA in PROXY_CA_CERT_B64.
# On a workstation and in GitHub Actions nothing of this is needed or done.

in_sbx() {
  [[ ${IS_SANDBOX:-} == 1 && -n ${PROXY_CA_CERT_B64:-} ]]
}
