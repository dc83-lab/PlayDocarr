---
client: Jellyfin for Android TV
client_version: 0.20.1
client_repository: https://github.com/jellyfin/jellyfin-androidtv
type: media_capabilities_report
format: markdown
---

<details>
<summary>Generated device profile</summary>

- Server compatibility: 10.11.0
```json
{
  "Name": "AndroidTV-Default",
  "MaxStreamingBitrate": 120000000,
  "MaxStaticBitrate": 100000000,
  "DirectPlayProfiles": [
    {
      "Container": "mkv,mp4,m4v,mov,ts",
      "AudioCodec": "aac,ac3,eac3,mp3,flac,opus",
      "VideoCodec": "h264,hevc,av1,vp9",
      "Type": "Video"
    },
    {
      "Container": "mp3,flac,aac,ogg",
      "Type": "Audio"
    }
  ],
  "TranscodingProfiles": [
    {
      "Container": "ts",
      "Type": "Video",
      "VideoCodec": "hevc,h264",
      "AudioCodec": "aac,ac3,eac3",
      "Protocol": "hls",
      "Context": "Streaming"
    }
  ],
  "CodecProfiles": [
    {
      "Type": "Video",
      "Codec": "hevc",
      "Conditions": [
        {
          "Condition": "EqualsAny",
          "Property": "VideoRangeType",
          "Value": "SDR|HDR10|HDR10Plus|HLG",
          "IsRequired": false
        }
      ]
    },
    {
      "Type": "Video",
      "Codec": "h264",
      "Conditions": [
        {
          "Condition": "LessThanEqual",
          "Property": "VideoLevel",
          "Value": "52",
          "IsRequired": false
        }
      ]
    }
  ],
  "SubtitleProfiles": [
    { "Format": "srt", "Method": "External" },
    { "Format": "ass", "Method": "Encode" }
  ]
}
```

</details>

<details>
<summary>Device codec decoders</summary>

- video/hevc: `c2.example.hevc.decoder`
- video/avc: `c2.example.avc.decoder`

</details>

<details>
<summary>Audio passthrough capabilities</summary>

- AC3: `true`
- EAC3: `true`

</details>

<details>
<summary>Known media types</summary>

- video/hevc
- video/avc

</details>

<details>
<summary>Codec HDR Support</summary>

- HEVC HDR10: `true`
- HEVC Dolby Vision: `false`

</details>

<details>
<summary>Display information</summary>

- Resolution: `3840x2160`
- HDR types: `HDR10, HLG`

</details>

<details>
<summary>Device</summary>

***Device brand***: `Example`  
***Device model***: `Example TV Box`  
***Device manufacturer***: `Example Devices`  

</details>
