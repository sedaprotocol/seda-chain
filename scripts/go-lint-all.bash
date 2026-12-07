#!/usr/bin/env bash

set -e -o pipefail

REPO_ROOT="$( cd -- "$( dirname -- "${BASH_SOURCE[0]}" )/.." &> /dev/null && pwd )"
export REPO_ROOT

run_golangci() {
  # sonic v1.14.0, pulled in by interchaintest, has no Go 1.26+ map iterator types.
  if [[ "$PWD" == "${REPO_ROOT}/interchaintest" || "$PWD" == "${REPO_ROOT}/interchaintest/"* ]]; then
    GOTOOLCHAIN=go1.25.14 golangci-lint run ./... -c "${REPO_ROOT}/.golangci.yml" --tests=false "$@"
  else
    golangci-lint run ./... -c "${REPO_ROOT}/.golangci.yml" --tests=false "$@"
  fi
}
export -f run_golangci

lint_module() {
  local root="$1"
  shift
  cd "$(dirname "$root")" &&
    echo "linting $(grep "^module" go.mod) [$(date -Iseconds -u)]" &&
    run_golangci "$@"
}
export -f lint_module

# if LINT_DIFF env is set, only lint the files in the current commit otherwise lint all files
if [[ -z "${LINT_DIFF:-}" ]]; then
  find "${REPO_ROOT}" -type f -name go.mod -print0 |
    xargs -0 -I{} bash -c 'lint_module "$@"' _ {} "$@"
else
  if [[ -z $GIT_DIFF ]]; then
    GIT_DIFF=$(git diff --name-only --diff-filter=d | grep \.go$ | grep -v \.pb\.go$) || true
  fi

  if [[ -z "$GIT_DIFF" ]]; then
    echo "no files to lint"
    exit 0
  fi

  for f in $(dirname $(echo "$GIT_DIFF" | tr -d "'") | uniq); do
    echo "linting $f [$(date -Iseconds -u)]" &&
    cd $f &&
    run_golangci "$@" &&
    cd $REPO_ROOT
  done
fi
