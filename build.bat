@echo off
rem Builds mskblob.exe and mskblob-cluster.exe in this folder, without debug information
rem or local paths. mskblob-cluster is built with cgo: it takes gcc or clang in the PATH.
setlocal
cd /d "%~dp0"
go build -trimpath -ldflags "-s -w" -o mskblob.exe ./cmd/mskblob
if errorlevel 1 (
    echo build of mskblob failed
    exit /b 1
)
"%~dp0mskblob.exe" version
pushd cmd\mskblob-cluster
go build -trimpath -ldflags "-s -w" -o ..\..\mskblob-cluster.exe .
if errorlevel 1 (
    popd
    echo build of mskblob-cluster failed: it takes a C compiler, gcc or clang, in the PATH
    exit /b 1
)
popd
"%~dp0mskblob-cluster.exe" version
