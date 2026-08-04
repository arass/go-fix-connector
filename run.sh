#!/bin/bash

echo "Execution started on $(date)."

# -----------------------------------------------------------------------------
# PROJECT STARTUP SCRIPT
# -----------------------------------------------------------------------------
# This script prepares the environment and starts the Go FIX Client.
#
# Usage:
#   chmod +x run.sh
#   ./run.sh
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
#    This allows developers to have their own local settings without
#    worrying about overwriting them on 'git pull'.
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
#    The app will write its logs and session data here.
mkdir -p log store

# 5. Fix/Download dependencies
#    This ensures go.sum is correct and the quickfix library is downloaded.
echo "System: Downloading dependencies (go mod tidy)..."
go mod tidy

# 6. Verify that Go will compile the FIX package from this checkout.
#
# This is a trading-safety check. If go.mod and the source imports do not agree,
# Go can resolve the package from its module cache instead. That could run an
# older downloaded implementation even though this script was started from a
# newer checkout.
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
#    We point to the entry point in cmd/thisgofix/
echo "System: Starting application..."
echo "-----------------------------------------------------------------------------"
go run cmd/thisgofix/main.go
