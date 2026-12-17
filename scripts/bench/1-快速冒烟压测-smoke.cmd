@echo off
title agent-onboard Bench - Smoke Test (Windows Sandbox + Linux)
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0run-bench.ps1" -Profile smoke -OpenReportDir
echo.
echo Finished. Press any key to close...
pause >nul
