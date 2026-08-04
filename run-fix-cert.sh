#!/bin/bash

# if you want logs: ./run-fix-cert.sh  &> last.test.run

START_TIME_SECONDS=$(date +%s)
echo "Run started on $(date) for this execution."

print_run_summary() {
    local exit_code=$?
    local end_time_seconds
    local elapsed_seconds

    end_time_seconds=$(date +%s)
    elapsed_seconds=$((end_time_seconds - START_TIME_SECONDS))

    echo "-----------------------------------------------------------------------------"
    echo "Run ended on $(date) for this execution."
    printf "Run duration: %02d:%02d:%02d (%d seconds)\n" \
        $((elapsed_seconds / 3600)) \
        $(((elapsed_seconds % 3600) / 60)) \
        $((elapsed_seconds % 60)) \
        "$elapsed_seconds"

    return "$exit_code"
}

trap print_run_summary EXIT

# -----------------------------------------------------------------------------
# PROJECT STARTUP SCRIPT
# -----------------------------------------------------------------------------
# This script prepares the environment and starts the Go FIX Client.
#
# Usage:
#   chmod +x run-fix-cert.sh
#   ./run-fix-cert.sh [arguments]
# -----------------------------------------------------------------------------

# 1. Stop if any command fails
set -e

echo "System: Preparing to start FIX Client..."

# 2. Check if 'go' is installed
if ! command -v go &> /dev/null; then
    echo "Error: 'go' command not found. Please install Go (1.20+) first."
    exit 1
fi

# 3. Check for config.cfg, copy from example if absent
if [ ! -f "config.cfg" ]; then
    if [ -f "config.cfg.example" ]; then
        echo "System: Initializing config.cfg from example template..."
        cp config.cfg.example config.cfg
        echo "WARNING: YOU MUST EDIT config.cfg to configure destination settings"
    else
        echo "Error: Neither config.cfg nor config.cfg.example found."
        exit 1
    fi
fi

# 4. Create necessary directories for the app
mkdir -p log store

# 5. Fix/Download dependencies
echo "System: Downloading dependencies (go mod tidy)..."
go mod tidy

# 6. Verify that Go will compile the FIX package from this checkout.
# Refuse to connect if a module-path mismatch would use an older downloaded
# package from Go's module cache.
expected_module="github.com/arass/fix-protocol-go-example"
actual_module="$(go list -m -f '{{.Path}}')"

if [ "$actual_module" != "$expected_module" ]; then
    echo "Critical Error: Unexpected Go module path: $actual_module"
    echo "Expected: $expected_module"
    echo "Refusing to start a live FIX session."
    exit 1
fi

expected_fix_dir="$(cd "$(dirname "$0")/fix" && pwd -P)"
resolved_fix_dir="$(go list -f '{{.Dir}}' "$expected_module/fix")"
resolved_fix_dir="$(cd "$resolved_fix_dir" && pwd -P)"

if [ "$resolved_fix_dir" != "$expected_fix_dir" ]; then
    echo "Critical Error: The FIX package resolved outside this checkout."
    echo "Resolved: $resolved_fix_dir"
    echo "Expected: $expected_fix_dir"
    echo "Refusing to start a live FIX session."
    exit 1
fi

echo "System: Verified local FIX package: $resolved_fix_dir"

# 7. Run the Application
#    "$@" passes all arguments from this script directly to the go run command.
echo "System: Starting application with args: $@"
echo "-----------------------------------------------------------------------------"
go run cmd/fixtest/main.go "$@"
