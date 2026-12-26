# Sourced by the disposable PG16 drills. Never start a daemon or pull an image.
pin_local_docker() {
  local endpoint variable
  # Context inspection reads local CLI metadata. Do not contact the daemon
  # until the effective socket has been checked and pinned for all descendants.
  if [[ -n ${DOCKER_HOST:-} && -n ${DOCKER_CONTEXT:-} ]]; then
    echo "Conflicting Docker host and context" >&2
    return 1
  fi
  endpoint=${DOCKER_HOST:-}
  if [[ -z $endpoint ]]; then
    endpoint=$(docker context inspect --format '{{.Endpoints.docker.Host}}') || return 1
  fi
  case "$endpoint" in
    unix:///var/run/docker.sock|unix:///run/docker.sock|"unix://$HOME/.docker/run/docker.sock"|"unix:///run/user/$(id -u)/docker.sock") ;;
    *) echo "Expected a local Docker socket" >&2; return 1 ;;
  esac
  [[ -S ${endpoint#unix://} ]] || { echo "Missing local Docker socket" >&2; return 1; }
  for variable in ${!DOCKER_@} ${!PG@}; do unset "$variable"; done
  unset INFERBRAID_TEST_POSTGRES_DSN INFERBRAID_TEST_RECOVERY_CONTAINER INFERBRAID_TEST_TARGET_CONTAINER
  mkdir "$1/docker"
  export DOCKER_HOST="$endpoint" DOCKER_CONFIG="$1/docker"
}
