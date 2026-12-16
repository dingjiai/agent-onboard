@echo off
title agent-onboard Bench - Full Exhaustive Matrix (2h+, Windows Sandbox + Linux)
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0run-bench.ps1" -Profile full -OpenReportDir
echo.
echo Finished. Press any key to close...
pause >nul
