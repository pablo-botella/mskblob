@echo off
rem Builds mskblob.exe in this folder, without debug information or local paths.
setlocal
cd /d "%~dp0"
go build -trimpath -ldflags "-s -w" -o mskblob.exe ./cmd/mskblob
if errorlevel 1 (
    echo build of mskblob failed
    exit /b 1
)
"%~dp0mskblob.exe" version
