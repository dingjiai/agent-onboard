@echo off
title agent-onboard Bench - Linux Full Matrix (WSL / Docker)
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0run-bench.ps1" -Profile full -Furnaces linux -OpenReportDir
echo.
echo Finished. Press any key to close...
pause >nul
