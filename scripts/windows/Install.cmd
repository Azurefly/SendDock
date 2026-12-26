@echo off
setlocal
set "SD_SOURCE=%~dp0"
powershell.exe -NoLogo -NoProfile -NonInteractive -Command "$ErrorActionPreference='Stop'; $dest=Join-Path $env:LOCALAPPDATA 'Programs\SendDock'; $null=New-Item -ItemType Directory -Force -Path $dest; foreach($file in @('SendDock.exe','senddock-cli.exe','README.txt','THIRD-PARTY.txt')){ $src=Join-Path $env:SD_SOURCE $file; if((Get-Item -LiteralPath $src).FullName -ne (Join-Path $dest $file)){Copy-Item -LiteralPath $src -Destination $dest -Force} }; $app=Join-Path $dest 'SendDock.exe'; $shell=New-Object -ComObject WScript.Shell; foreach($key in @('Programs','SendTo')){ $place=[Environment]::GetFolderPath($key); $lnk=$shell.CreateShortcut((Join-Path $place 'SendDock.lnk')); $lnk.TargetPath=$app; $lnk.WorkingDirectory=$dest; if($key -eq 'SendTo'){$lnk.Arguments='desk --'}; $lnk.Save() }; Write-Host 'Installed for the current user. Start menu and Send To shortcuts are ready.'"
if errorlevel 1 (
 echo Installation failed. Close other copies or run SendDock.exe from this folder.
 pause
 exit /b 1
)
start "" "%LOCALAPPDATA%\Programs\SendDock\SendDock.exe"
