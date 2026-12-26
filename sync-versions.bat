@echo off
rem Makes cmd\mskblob-cluster ask for the version of mskblob that this repository
rem is at, once that version is published: the module of the cluster is another
rem module, and takes mskblob from its tag, not from this folder.
rem It changes go.mod and go.sum of the cluster and nothing else: no git.
setlocal
cd /d "%~dp0"
for /f "usebackq delims=" %%v in (`mkskill -tag`) do set TAG=%%v
if "%TAG%"=="" (
    echo ERROR: mkskill -tag gave no version
    exit /b 1
)
git ls-remote --exit-code --tags origin %TAG% >NUL 2>&1
if errorlevel 1 (
    echo ERROR: %TAG% is not published yet: run __publish.bat first
    exit /b 1
)
set GOWORK=off
set GOFLAGS=-mod=mod
pushd cmd\mskblob-cluster
go get github.com/pablo-botella/mskblob@%TAG%
if errorlevel 1 (
    popd
    echo ERROR: %TAG% could not be fetched: the proxy may take a minute to see a new tag
    exit /b 1
)
go mod tidy
if errorlevel 1 (
    popd
    exit /b 1
)
echo.
echo cmd\mskblob-cluster now asks for:
findstr /c:"pablo-botella/mskblob " go.mod
popd
