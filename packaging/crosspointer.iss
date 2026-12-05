; CrossPointer - Guido Cauli <guido.cauli@gmail.com>
; Windows installer for Inno Setup 6 (https://jrsoftware.org/isinfo.php).
; Build the binaries first (from the source root):
;   set GOOS=windows & set GOARCH=amd64
;   go build -ldflags "-s -w -H=windowsgui" -o dist\crosspointer.exe ./cmd/crosspointer
;   set CGO_ENABLED=0 & go build -ldflags "-s -w" -o dist\crosspointerd.exe ./cmd/crosspointerd
; then compile this script with ISCC.exe packaging\crosspointer.iss
#define AppName "CrossPointer"
#define AppVersion "2026.12.2"

[Setup]
AppName={#AppName}
AppVersion={#AppVersion}
AppPublisher=Guido Cauli <guido.cauli@gmail.com>
DefaultDirName={autopf}\{#AppName}
DefaultGroupName={#AppName}
OutputDir=..\dist
OutputBaseFilename=crosspointer-{#AppVersion}-setup
Compression=lzma2
SolidCompression=yes
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
UninstallDisplayIcon={app}\crosspointer.exe

[Files]
Source: "..\dist\crosspointer.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\dist\crosspointerd.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\README.md"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{group}\{#AppName}"; Filename: "{app}\crosspointer.exe"
Name: "{group}\Uninstall {#AppName}"; Filename: "{uninstallexe}"
Name: "{autodesktop}\{#AppName}"; Filename: "{app}\crosspointer.exe"; Tasks: desktopicon
Name: "{userstartup}\{#AppName}"; Filename: "{app}\crosspointer.exe"; Tasks: autostart

[Tasks]
Name: "desktopicon"; Description: "Create a desktop icon"; Flags: unchecked
Name: "autostart"; Description: "Start CrossPointer when I sign in"; Flags: unchecked

[Run]
Filename: "{app}\crosspointer.exe"; Description: "Start CrossPointer"; Flags: nowait postinstall skipifsilent
