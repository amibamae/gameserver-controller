@echo off
REM Work in the checkout containing this script, not the caller's directory.
pushd "%~dp0" || exit /b 1

REM Get all local branches (not on remote)
for /f "delims=" %b in ('git branch --format="%(refname:short)" ^| findstr -v "origin/"') do (
    set BRANCH=%b
    REM Check if remote exists for this branch
    if not "%BRANCH%"=="" (
        git ls-remote --heads origin | findstr /r "(^[0-9a-f]+\s+refs/heads/%BRANCH%$|^\s*missing)" >nul 2>&1
        if errorlevel 1 (
            echo UNPUBLISHED: %BRANCH%
        ) else (
            echo PUBLISHED: %BRANCH%
        )
    )
)

popd
