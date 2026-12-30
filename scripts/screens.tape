# The README's screenshots. Run it with scripts/screens.sh, which starts the scene and
# sets SEAGULL_SCREENS_SOCKET. The recording itself is thrown away: only the pictures stay.
# (No Hide: vhs takes no picture while the recording is hidden.)
Output screens.gif

Set FontFamily "JetBrainsMono Nerd Font"
Set FontSize 16
Set Width 1480
Set Height 860
Set Padding 0
Set Framerate 10

Type `exec seagull --attach "$SEAGULL_SCREENS_SOCKET"`
Enter
Sleep 3s
Screenshot docs/images/overview.png
Ctrl+p
Sleep 500ms
Type "shop"
Sleep 500ms
Screenshot docs/images/palette.png
Enter
Sleep 1s
Screenshot docs/images/app.png
Type "d"
Sleep 2s
Screenshot docs/images/docker.png
Sleep 300ms
Type "q"
Sleep 300ms
