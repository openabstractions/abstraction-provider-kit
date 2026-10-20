# whisper.cpp

A local whisper.cpp model takes about eight and a half minutes of 16 kHz mono
speech in one recording, and less at higher rates or in stereo: about a minute
and a half at 48 kHz stereo. A longer recording is `invalid` with
`content:too-large`.
