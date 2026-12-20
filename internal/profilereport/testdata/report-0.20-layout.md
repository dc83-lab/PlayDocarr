---
client: Jellyfin for Android TV
client_version: 0.20.1
client_repository: https://github.com/jellyfin/jellyfin-androidtv
type: media_capabilities_report
format: markdown
---


<details>
<summary>Generated device profile</summary>

- Server compatibility: 12.4

```json
{
    "Name": "AndroidTV-Default",
    "MaxStreamingBitrate": 200000000,
    "MaxStaticBitrate": 200000000,
    "DirectPlayProfiles": [
        {
            "Container": "mkv,mp4,m4v,mov,ts,webm",
            "AudioCodec": "aac,ac3,eac3,flac,mp3,opus",
            "VideoCodec": "av1,h264,hevc,vp9",
            "Type": "Video"
        },
        {
            "Container": "",
            "AudioCodec": "aac,ac3,eac3,flac,mp3,opus",
            "VideoCodec": "",
            "Type": "Audio"
        }
    ],
    "TranscodingProfiles": [
        {
            "Container": "ts",
            "Type": "Video",
            "VideoCodec": "hevc,h264",
            "AudioCodec": "aac,ac3,eac3,mp3",
            "Protocol": "hls",
            "EnableSubtitlesInManifest": true,
            "Conditions": []
        },
        {
            "Container": "ts",
            "Type": "Audio",
            "VideoCodec": "",
            "AudioCodec": "aac",
            "Protocol": "hls",
            "Conditions": []
        }
    ],
    "CodecProfiles": [
        {
            "Type": "Video",
            "Codec": "hevc",
            "Conditions": [
                {
                    "Condition": "NotEquals",
                    "Property": "VideoRangeType",
                    "Value": "DOVIInvalid|DOVIWithEL",
                    "IsRequired": false
                }
            ]
        }
    ]
}
```

</details>


<details>
<summary>Device codec decoders</summary>

- **example.video.decoder.hevc (example.video.decoder.hevc)**

</details>


<details>
<summary>Display information</summary>

***Id***: `0`  
***Name***: `Built-in Screen`  
***Refresh rate***: `59.94006`  
***Any HDR***: `true`  
***HDR capabilities***: 
- Dolby Vision: false
- HDR10: true
- HLG: true
  

</details>

### App information

***App version***: `0.20.1` (`200199`)  
***Package name***: `org.jellyfin.androidtv`  

### Device information

***Android version***: `14`  
***Device brand***: `EXAMPLEBRAND`  
***Device product***: `EX-1000`  
***Device model***: `Example 4K Box`  
***Device manufacturer***: `Example Devices Ltd`  
***Device codename***: `EXC`  
***Device SKU***: `unknown`  
***Device SOC***: `EXAMPLESOC1`  
