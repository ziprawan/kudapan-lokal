package unityfs

import "fmt"

// ArchiveFlags stores UnityFS header flag bits (ArchiveFlags / ArchiveFlagsOld).
type ArchiveFlags uint32

const (
	// ArchiveFlagCompressionTypeMask masks bits 0..5 for CompressionType.
	ArchiveFlagCompressionTypeMask ArchiveFlags = 0x3F
	// ArchiveFlagBlocksAndDirectoryInfoCombined indicates BlocksInfo and DirectoryInfo are combined.
	ArchiveFlagBlocksAndDirectoryInfoCombined ArchiveFlags = 0x40
	// ArchiveFlagBlocksInfoAtTheEnd indicates BlocksInfo is stored at the end of the bundle file.
	ArchiveFlagBlocksInfoAtTheEnd ArchiveFlags = 0x80
	// ArchiveFlagOldWebPluginCompatibility is a legacy Unity Web Player compatibility flag.
	ArchiveFlagOldWebPluginCompatibility ArchiveFlags = 0x100
	// ArchiveFlagBlockInfoNeedPaddingAtStart indicates 16-byte alignment before data blocks
	// on modern Unity versions (>= 2020.3.34, >= 2021.3.2, >= 2022.1.1).
	ArchiveFlagBlockInfoNeedPaddingAtStart ArchiveFlags = 0x200
	// ArchiveFlagOldUsesAssetBundleEncryption indicates Unity CN encryption on older Unity versions.
	ArchiveFlagOldUsesAssetBundleEncryption ArchiveFlags = 0x200
	// ArchiveFlagUsesAssetBundleEncryption indicates Unity CN encryption on modern Unity versions (0x400 | 0x1000).
	ArchiveFlagUsesAssetBundleEncryption ArchiveFlags = 0x1400
)

// DirectoryFlagSerializedFile indicates a UnityFS directory node marked as a SerializedFile.
const DirectoryFlagSerializedFile uint32 = 0x4

// BuildTarget identifies the Unity target platform stored in a SerializedFile header.
type BuildTarget int32

const (
	BuildTargetNoTarget                 BuildTarget = -2
	BuildTargetDashboardWidget          BuildTarget = 1
	BuildTargetStandaloneOSX            BuildTarget = 2
	BuildTargetStandaloneOSXPPC         BuildTarget = 3
	BuildTargetStandaloneOSXIntel       BuildTarget = 4
	BuildTargetStandaloneWindows        BuildTarget = 5
	BuildTargetWebPlayer                BuildTarget = 6
	BuildTargetWebPlayerStreamed        BuildTarget = 7
	BuildTargetWii                      BuildTarget = 8
	BuildTargetIOS                      BuildTarget = 9
	BuildTargetPS3                      BuildTarget = 10
	BuildTargetXBOX360                  BuildTarget = 11
	BuildTargetAndroid                  BuildTarget = 13
	BuildTargetStandaloneGLESEmu        BuildTarget = 14
	BuildTargetNaCl                     BuildTarget = 16
	BuildTargetStandaloneLinux          BuildTarget = 17
	BuildTargetFlashPlayer              BuildTarget = 18
	BuildTargetStandaloneWindows64      BuildTarget = 19
	BuildTargetWebGL                    BuildTarget = 20
	BuildTargetWSAPlayer                BuildTarget = 21
	BuildTargetStandaloneLinux64        BuildTarget = 24
	BuildTargetStandaloneLinuxUniversal BuildTarget = 25
	BuildTargetWP8Player                BuildTarget = 26
	BuildTargetStandaloneOSXIntel64     BuildTarget = 27
	BuildTargetBlackBerry               BuildTarget = 28
	BuildTargetTizen                    BuildTarget = 29
	BuildTargetPSP2                     BuildTarget = 30
	BuildTargetPS4                      BuildTarget = 31
	BuildTargetPSM                      BuildTarget = 32
	BuildTargetXboxOne                  BuildTarget = 33
	BuildTargetSamsungTV                BuildTarget = 34
	BuildTargetN3DS                     BuildTarget = 35
	BuildTargetWiiU                     BuildTarget = 36
	BuildTargetTvOS                     BuildTarget = 37
	BuildTargetSwitch                   BuildTarget = 38
	BuildTargetUnknownPlatform          BuildTarget = 3716
)

var buildTargetNames = map[BuildTarget]string{
	BuildTargetNoTarget:                 "NoTarget",
	BuildTargetDashboardWidget:          "DashboardWidget",
	BuildTargetStandaloneOSX:            "StandaloneOSX",
	BuildTargetStandaloneOSXPPC:         "StandaloneOSXPPC",
	BuildTargetStandaloneOSXIntel:       "StandaloneOSXIntel",
	BuildTargetStandaloneWindows:        "StandaloneWindows",
	BuildTargetWebPlayer:                "WebPlayer",
	BuildTargetWebPlayerStreamed:        "WebPlayerStreamed",
	BuildTargetWii:                      "Wii",
	BuildTargetIOS:                      "iOS",
	BuildTargetPS3:                      "PS3",
	BuildTargetXBOX360:                  "XBOX360",
	BuildTargetAndroid:                  "Android",
	BuildTargetStandaloneGLESEmu:        "StandaloneGLESEmu",
	BuildTargetNaCl:                     "NaCl",
	BuildTargetStandaloneLinux:          "StandaloneLinux",
	BuildTargetFlashPlayer:              "FlashPlayer",
	BuildTargetStandaloneWindows64:      "StandaloneWindows64",
	BuildTargetWebGL:                    "WebGL",
	BuildTargetWSAPlayer:                "WSAPlayer",
	BuildTargetStandaloneLinux64:        "StandaloneLinux64",
	BuildTargetStandaloneLinuxUniversal: "StandaloneLinuxUniversal",
	BuildTargetWP8Player:                "WP8Player",
	BuildTargetStandaloneOSXIntel64:     "StandaloneOSXIntel64",
	BuildTargetBlackBerry:               "BlackBerry",
	BuildTargetTizen:                    "Tizen",
	BuildTargetPSP2:                     "PSP2",
	BuildTargetPS4:                      "PS4",
	BuildTargetPSM:                      "PSM",
	BuildTargetXboxOne:                  "XboxOne",
	BuildTargetSamsungTV:                "SamsungTV",
	BuildTargetN3DS:                     "N3DS",
	BuildTargetWiiU:                     "WiiU",
	BuildTargetTvOS:                     "tvOS",
	BuildTargetSwitch:                   "Switch",
	BuildTargetUnknownPlatform:          "UnknownPlatform",
}

// String returns the human-readable BuildTarget name.
func (b BuildTarget) String() string {
	if name, ok := buildTargetNames[b]; ok {
		return name
	}
	return fmt.Sprintf("BuildTarget(%d)", int32(b))
}

// ClassIDType identifies a Unity engine class ID.
type ClassIDType int32

const (
	ClassIDUnknownType                                 ClassIDType = -1
	ClassIDObject                                      ClassIDType = 0
	ClassIDGameObject                                  ClassIDType = 1
	ClassIDComponent                                   ClassIDType = 2
	ClassIDLevelGameManager                            ClassIDType = 3
	ClassIDTransform                                   ClassIDType = 4
	ClassIDTimeManager                                 ClassIDType = 5
	ClassIDGlobalGameManager                           ClassIDType = 6
	ClassIDBehaviour                                   ClassIDType = 8
	ClassIDGameManager                                 ClassIDType = 9
	ClassIDAudioManager                                ClassIDType = 11
	ClassIDParticleAnimator                            ClassIDType = 12
	ClassIDInputManager                                ClassIDType = 13
	ClassIDEllipsoidParticleEmitter                    ClassIDType = 15
	ClassIDPipeline                                    ClassIDType = 17
	ClassIDEditorExtension                             ClassIDType = 18
	ClassIDPhysics2DSettings                           ClassIDType = 19
	ClassIDCamera                                      ClassIDType = 20
	ClassIDMaterial                                    ClassIDType = 21
	ClassIDMeshRenderer                                ClassIDType = 23
	ClassIDRenderer                                    ClassIDType = 25
	ClassIDParticleRenderer                            ClassIDType = 26
	ClassIDTexture                                     ClassIDType = 27
	ClassIDTexture2D                                   ClassIDType = 28
	ClassIDOcclusionCullingSettings                    ClassIDType = 29
	ClassIDGraphicsSettings                            ClassIDType = 30
	ClassIDMeshFilter                                  ClassIDType = 33
	ClassIDOcclusionPortal                             ClassIDType = 41
	ClassIDMesh                                        ClassIDType = 43
	ClassIDSkybox                                      ClassIDType = 45
	ClassIDQualitySettings                             ClassIDType = 47
	ClassIDShader                                      ClassIDType = 48
	ClassIDTextAsset                                   ClassIDType = 49
	ClassIDRigidbody2D                                 ClassIDType = 50
	ClassIDPhysics2DManager                            ClassIDType = 51
	ClassIDCollider2D                                  ClassIDType = 53
	ClassIDRigidbody                                   ClassIDType = 54
	ClassIDPhysicsManager                              ClassIDType = 55
	ClassIDCollider                                    ClassIDType = 56
	ClassIDJoint                                       ClassIDType = 57
	ClassIDCircleCollider2D                            ClassIDType = 58
	ClassIDHingeJoint                                  ClassIDType = 59
	ClassIDPolygonCollider2D                           ClassIDType = 60
	ClassIDBoxCollider2D                               ClassIDType = 61
	ClassIDPhysicsMaterial2D                           ClassIDType = 62
	ClassIDMeshCollider                                ClassIDType = 64
	ClassIDBoxCollider                                 ClassIDType = 65
	ClassIDCompositeCollider2D                         ClassIDType = 66
	ClassIDEdgeCollider2D                              ClassIDType = 68
	ClassIDCapsuleCollider2D                           ClassIDType = 70
	ClassIDComputeShader                               ClassIDType = 72
	ClassIDAnimationClip                               ClassIDType = 74
	ClassIDConstantForce                               ClassIDType = 75
	ClassIDWorldParticleCollider                       ClassIDType = 76
	ClassIDTagManager                                  ClassIDType = 78
	ClassIDAudioListener                               ClassIDType = 81
	ClassIDAudioSource                                 ClassIDType = 82
	ClassIDAudioClip                                   ClassIDType = 83
	ClassIDRenderTexture                               ClassIDType = 84
	ClassIDCustomRenderTexture                         ClassIDType = 86
	ClassIDMeshParticleEmitter                         ClassIDType = 87
	ClassIDParticleEmitter                             ClassIDType = 88
	ClassIDCubemap                                     ClassIDType = 89
	ClassIDAvatar                                      ClassIDType = 90
	ClassIDAnimatorController                          ClassIDType = 91
	ClassIDGUILayer                                    ClassIDType = 92
	ClassIDRuntimeAnimatorController                   ClassIDType = 93
	ClassIDScriptMapper                                ClassIDType = 94
	ClassIDAnimator                                    ClassIDType = 95
	ClassIDTrailRenderer                               ClassIDType = 96
	ClassIDDelayedCallManager                          ClassIDType = 98
	ClassIDTextMesh                                    ClassIDType = 102
	ClassIDRenderSettings                              ClassIDType = 104
	ClassIDLight                                       ClassIDType = 108
	ClassIDCGProgram                                   ClassIDType = 109
	ClassIDBaseAnimationTrack                          ClassIDType = 110
	ClassIDAnimation                                   ClassIDType = 111
	ClassIDMonoBehaviour                               ClassIDType = 114
	ClassIDMonoScript                                  ClassIDType = 115
	ClassIDMonoManager                                 ClassIDType = 116
	ClassIDTexture3D                                   ClassIDType = 117
	ClassIDNewAnimationTrack                           ClassIDType = 118
	ClassIDProjector                                   ClassIDType = 119
	ClassIDLineRenderer                                ClassIDType = 120
	ClassIDFlare                                       ClassIDType = 121
	ClassIDHalo                                        ClassIDType = 122
	ClassIDLensFlare                                   ClassIDType = 123
	ClassIDFlareLayer                                  ClassIDType = 124
	ClassIDHaloLayer                                   ClassIDType = 125
	ClassIDNavMeshProjectSettings                      ClassIDType = 126
	ClassIDHaloManager                                 ClassIDType = 127
	ClassIDFont                                        ClassIDType = 128
	ClassIDPlayerSettings                              ClassIDType = 129
	ClassIDNamedObject                                 ClassIDType = 130
	ClassIDGUITexture                                  ClassIDType = 131
	ClassIDGUIText                                     ClassIDType = 132
	ClassIDGUIElement                                  ClassIDType = 133
	ClassIDPhysicMaterial                              ClassIDType = 134
	ClassIDSphereCollider                              ClassIDType = 135
	ClassIDCapsuleCollider                             ClassIDType = 136
	ClassIDSkinnedMeshRenderer                         ClassIDType = 137
	ClassIDFixedJoint                                  ClassIDType = 138
	ClassIDRaycastCollider                             ClassIDType = 140
	ClassIDBuildSettings                               ClassIDType = 141
	ClassIDAssetBundle                                 ClassIDType = 142
	ClassIDCharacterController                         ClassIDType = 143
	ClassIDCharacterJoint                              ClassIDType = 144
	ClassIDSpringJoint                                 ClassIDType = 145
	ClassIDWheelCollider                               ClassIDType = 146
	ClassIDResourceManager                             ClassIDType = 147
	ClassIDNetworkView                                 ClassIDType = 148
	ClassIDNetworkManager                              ClassIDType = 149
	ClassIDPreloadData                                 ClassIDType = 150
	ClassIDMovieTexture                                ClassIDType = 152
	ClassIDConfigurableJoint                           ClassIDType = 153
	ClassIDTerrainCollider                             ClassIDType = 154
	ClassIDMasterServerInterface                       ClassIDType = 155
	ClassIDTerrainData                                 ClassIDType = 156
	ClassIDLightmapSettings                            ClassIDType = 157
	ClassIDWebCamTexture                               ClassIDType = 158
	ClassIDEditorSettings                              ClassIDType = 159
	ClassIDInteractiveCloth                            ClassIDType = 160
	ClassIDClothRenderer                               ClassIDType = 161
	ClassIDEditorUserSettings                          ClassIDType = 162
	ClassIDSkinnedCloth                                ClassIDType = 163
	ClassIDAudioReverbFilter                           ClassIDType = 164
	ClassIDAudioHighPassFilter                         ClassIDType = 165
	ClassIDAudioChorusFilter                           ClassIDType = 166
	ClassIDAudioReverbZone                             ClassIDType = 167
	ClassIDAudioEchoFilter                             ClassIDType = 168
	ClassIDAudioLowPassFilter                          ClassIDType = 169
	ClassIDAudioDistortionFilter                       ClassIDType = 170
	ClassIDSparseTexture                               ClassIDType = 171
	ClassIDAudioBehaviour                              ClassIDType = 180
	ClassIDAudioFilter                                 ClassIDType = 181
	ClassIDWindZone                                    ClassIDType = 182
	ClassIDCloth                                       ClassIDType = 183
	ClassIDSubstanceArchive                            ClassIDType = 184
	ClassIDProceduralMaterial                          ClassIDType = 185
	ClassIDProceduralTexture                           ClassIDType = 186
	ClassIDTexture2DArray                              ClassIDType = 187
	ClassIDCubemapArray                                ClassIDType = 188
	ClassIDOffMeshLink                                 ClassIDType = 191
	ClassIDOcclusionArea                               ClassIDType = 192
	ClassIDTree                                        ClassIDType = 193
	ClassIDNavMeshObsolete                             ClassIDType = 194
	ClassIDNavMeshAgent                                ClassIDType = 195
	ClassIDNavMeshSettings                             ClassIDType = 196
	ClassIDLightProbesLegacy                           ClassIDType = 197
	ClassIDParticleSystem                              ClassIDType = 198
	ClassIDParticleSystemRenderer                      ClassIDType = 199
	ClassIDShaderVariantCollection                     ClassIDType = 200
	ClassIDLODGroup                                    ClassIDType = 205
	ClassIDBlendTree                                   ClassIDType = 206
	ClassIDMotion                                      ClassIDType = 207
	ClassIDNavMeshObstacle                             ClassIDType = 208
	ClassIDSortingGroup                                ClassIDType = 210
	ClassIDSpriteRenderer                              ClassIDType = 212
	ClassIDSprite                                      ClassIDType = 213
	ClassIDCachedSpriteAtlas                           ClassIDType = 214
	ClassIDReflectionProbe                             ClassIDType = 215
	ClassIDReflectionProbes                            ClassIDType = 216
	ClassIDTerrain                                     ClassIDType = 218
	ClassIDLightProbeGroup                             ClassIDType = 220
	ClassIDAnimatorOverrideController                  ClassIDType = 221
	ClassIDCanvasRenderer                              ClassIDType = 222
	ClassIDCanvas                                      ClassIDType = 223
	ClassIDRectTransform                               ClassIDType = 224
	ClassIDCanvasGroup                                 ClassIDType = 225
	ClassIDBillboardAsset                              ClassIDType = 226
	ClassIDBillboardRenderer                           ClassIDType = 227
	ClassIDSpeedTreeWindAsset                          ClassIDType = 228
	ClassIDAnchoredJoint2D                             ClassIDType = 229
	ClassIDJoint2D                                     ClassIDType = 230
	ClassIDSpringJoint2D                               ClassIDType = 231
	ClassIDDistanceJoint2D                             ClassIDType = 232
	ClassIDHingeJoint2D                                ClassIDType = 233
	ClassIDSliderJoint2D                               ClassIDType = 234
	ClassIDWheelJoint2D                                ClassIDType = 235
	ClassIDClusterInputManager                         ClassIDType = 236
	ClassIDBaseVideoTexture                            ClassIDType = 237
	ClassIDNavMeshData                                 ClassIDType = 238
	ClassIDAudioMixer                                  ClassIDType = 240
	ClassIDAudioMixerController                        ClassIDType = 241
	ClassIDAudioMixerGroupController                   ClassIDType = 243
	ClassIDAudioMixerEffectController                  ClassIDType = 244
	ClassIDAudioMixerSnapshotController                ClassIDType = 245
	ClassIDPhysicsUpdateBehaviour2D                    ClassIDType = 246
	ClassIDConstantForce2D                             ClassIDType = 247
	ClassIDEffector2D                                  ClassIDType = 248
	ClassIDAreaEffector2D                              ClassIDType = 249
	ClassIDPointEffector2D                             ClassIDType = 250
	ClassIDPlatformEffector2D                          ClassIDType = 251
	ClassIDSurfaceEffector2D                           ClassIDType = 252
	ClassIDBuoyancyEffector2D                          ClassIDType = 253
	ClassIDRelativeJoint2D                             ClassIDType = 254
	ClassIDFixedJoint2D                                ClassIDType = 255
	ClassIDFrictionJoint2D                             ClassIDType = 256
	ClassIDTargetJoint2D                               ClassIDType = 257
	ClassIDLightProbes                                 ClassIDType = 258
	ClassIDLightProbeProxyVolume                       ClassIDType = 259
	ClassIDSampleClip                                  ClassIDType = 271
	ClassIDAudioMixerSnapshot                          ClassIDType = 272
	ClassIDAudioMixerGroup                             ClassIDType = 273
	ClassIDNScreenBridge                               ClassIDType = 280
	ClassIDAssetBundleManifest                         ClassIDType = 290
	ClassIDUnityAdsManager                             ClassIDType = 292
	ClassIDRuntimeInitializeOnLoadManager              ClassIDType = 300
	ClassIDCloudWebServicesManager                     ClassIDType = 301
	ClassIDUnityAnalyticsManager                       ClassIDType = 303
	ClassIDCrashReportManager                          ClassIDType = 304
	ClassIDPerformanceReportingManager                 ClassIDType = 305
	ClassIDUnityConnectSettings                        ClassIDType = 310
	ClassIDAvatarMask                                  ClassIDType = 319
	ClassIDPlayableDirector                            ClassIDType = 320
	ClassIDVideoPlayer                                 ClassIDType = 328
	ClassIDVideoClip                                   ClassIDType = 329
	ClassIDParticleSystemForceField                    ClassIDType = 330
	ClassIDSpriteMask                                  ClassIDType = 331
	ClassIDWorldAnchor                                 ClassIDType = 362
	ClassIDOcclusionCullingData                        ClassIDType = 363
	ClassIDSmallestEditorClassID                       ClassIDType = 1000
	ClassIDPrefabInstance                              ClassIDType = 1001
	ClassIDEditorExtensionImpl                         ClassIDType = 1002
	ClassIDAssetImporter                               ClassIDType = 1003
	ClassIDAssetDatabaseV1                             ClassIDType = 1004
	ClassIDMesh3DSImporter                             ClassIDType = 1005
	ClassIDTextureImporter                             ClassIDType = 1006
	ClassIDShaderImporter                              ClassIDType = 1007
	ClassIDComputeShaderImporter                       ClassIDType = 1008
	ClassIDAudioImporter                               ClassIDType = 1020
	ClassIDHierarchyState                              ClassIDType = 1026
	ClassIDGUIDSerializer                              ClassIDType = 1027
	ClassIDAssetMetaData                               ClassIDType = 1028
	ClassIDDefaultAsset                                ClassIDType = 1029
	ClassIDDefaultImporter                             ClassIDType = 1030
	ClassIDTextScriptImporter                          ClassIDType = 1031
	ClassIDSceneAsset                                  ClassIDType = 1032
	ClassIDNativeFormatImporter                        ClassIDType = 1034
	ClassIDMonoImporter                                ClassIDType = 1035
	ClassIDAssetServerCache                            ClassIDType = 1037
	ClassIDLibraryAssetImporter                        ClassIDType = 1038
	ClassIDModelImporter                               ClassIDType = 1040
	ClassIDFBXImporter                                 ClassIDType = 1041
	ClassIDTrueTypeFontImporter                        ClassIDType = 1042
	ClassIDMovieImporter                               ClassIDType = 1044
	ClassIDEditorBuildSettings                         ClassIDType = 1045
	ClassIDDDSImporter                                 ClassIDType = 1046
	ClassIDInspectorExpandedState                      ClassIDType = 1048
	ClassIDAnnotationManager                           ClassIDType = 1049
	ClassIDPluginImporter                              ClassIDType = 1050
	ClassIDEditorUserBuildSettings                     ClassIDType = 1051
	ClassIDPVRImporter                                 ClassIDType = 1052
	ClassIDASTCImporter                                ClassIDType = 1053
	ClassIDKTXImporter                                 ClassIDType = 1054
	ClassIDIHVImageFormatImporter                      ClassIDType = 1055
	ClassIDAnimatorStateTransition                     ClassIDType = 1101
	ClassIDAnimatorState                               ClassIDType = 1102
	ClassIDHumanTemplate                               ClassIDType = 1105
	ClassIDAnimatorStateMachine                        ClassIDType = 1107
	ClassIDPreviewAnimationClip                        ClassIDType = 1108
	ClassIDAnimatorTransition                          ClassIDType = 1109
	ClassIDSpeedTreeImporter                           ClassIDType = 1110
	ClassIDAnimatorTransitionBase                      ClassIDType = 1111
	ClassIDSubstanceImporter                           ClassIDType = 1112
	ClassIDLightmapParameters                          ClassIDType = 1113
	ClassIDLightingDataAsset                           ClassIDType = 1120
	ClassIDGISRaster                                   ClassIDType = 1121
	ClassIDGISRasterImporter                           ClassIDType = 1122
	ClassIDCadImporter                                 ClassIDType = 1123
	ClassIDSketchUpImporter                            ClassIDType = 1124
	ClassIDBuildReport                                 ClassIDType = 1125
	ClassIDPackedAssets                                ClassIDType = 1126
	ClassIDVideoClipImporter                           ClassIDType = 1127
	ClassIDActivationLogComponent                      ClassIDType = 2000
	ClassIDInt                                         ClassIDType = 100000
	ClassIDBool                                        ClassIDType = 100001
	ClassIDFloat                                       ClassIDType = 100002
	ClassIDMonoObject                                  ClassIDType = 100003
	ClassIDCollision                                   ClassIDType = 100004
	ClassIDVector3f                                    ClassIDType = 100005
	ClassIDRootMotionData                              ClassIDType = 100006
	ClassIDCollision2D                                 ClassIDType = 100007
	ClassIDAudioMixerLiveUpdateFloat                   ClassIDType = 100008
	ClassIDAudioMixerLiveUpdateBool                    ClassIDType = 100009
	ClassIDPolygon2D                                   ClassIDType = 100010
	ClassIDVoid                                        ClassIDType = 100011
	ClassIDTilemapCollider2D                           ClassIDType = 19719996
	ClassIDAssetImporterLog                            ClassIDType = 41386430
	ClassIDVFXRenderer                                 ClassIDType = 73398921
	ClassIDSerializableManagedRefTestClass             ClassIDType = 76251197
	ClassIDGrid                                        ClassIDType = 156049354
	ClassIDScenesUsingAssets                           ClassIDType = 156483287
	ClassIDArticulationBody                            ClassIDType = 171741748
	ClassIDPreset                                      ClassIDType = 181963792
	ClassIDEmptyObject                                 ClassIDType = 277625683
	ClassIDIConstraint                                 ClassIDType = 285090594
	ClassIDTestObjectWithSpecialLayoutOne              ClassIDType = 293259124
	ClassIDAssemblyDefinitionReferenceImporter         ClassIDType = 294290339
	ClassIDSiblingDerived                              ClassIDType = 334799969
	ClassIDTestObjectWithSerializedMapStringNonAligned ClassIDType = 342846651
	ClassIDSubDerived                                  ClassIDType = 367388927
	ClassIDAssetImportInProgressProxy                  ClassIDType = 369655926
	ClassIDPluginBuildInfo                             ClassIDType = 382020655
	ClassIDEditorProjectAccess                         ClassIDType = 426301858
	ClassIDPrefabImporter                              ClassIDType = 468431735
	ClassIDTestObjectWithSerializedArray               ClassIDType = 478637458
	ClassIDTestObjectWithSerializedAnimationCurve      ClassIDType = 478637459
	ClassIDTilemapRenderer                             ClassIDType = 483693784
	ClassIDScriptableCamera                            ClassIDType = 488575907
	ClassIDSpriteAtlasAsset                            ClassIDType = 612988286
	ClassIDSpriteAtlasDatabase                         ClassIDType = 638013454
	ClassIDAudioBuildInfo                              ClassIDType = 641289076
	ClassIDCachedSpriteAtlasRuntimeData                ClassIDType = 644342135
	ClassIDRendererFake                                ClassIDType = 646504946
	ClassIDAssemblyDefinitionReferenceAsset            ClassIDType = 662584278
	ClassIDBuiltAssetBundleInfoSet                     ClassIDType = 668709126
	ClassIDSpriteAtlas                                 ClassIDType = 687078895
	ClassIDRayTracingShaderImporter                    ClassIDType = 747330370
	ClassIDRayTracingShader                            ClassIDType = 825902497
	ClassIDLightingSettings                            ClassIDType = 850595691
	ClassIDPlatformModuleSetup                         ClassIDType = 877146078
	ClassIDVersionControlSettings                      ClassIDType = 890905787
	ClassIDAimConstraint                               ClassIDType = 895512359
	ClassIDVFXManager                                  ClassIDType = 937362698
	ClassIDVisualEffectSubgraph                        ClassIDType = 994735392
	ClassIDVisualEffectSubgraphOperator                ClassIDType = 994735403
	ClassIDVisualEffectSubgraphBlock                   ClassIDType = 994735404
	ClassIDLocalizationImporter                        ClassIDType = 1027052791
	ClassIDDerived                                     ClassIDType = 1091556383
	ClassIDPropertyModificationsTargetTestObject       ClassIDType = 1111377672
	ClassIDReferencesArtifactGenerator                 ClassIDType = 1114811875
	ClassIDAssemblyDefinitionAsset                     ClassIDType = 1152215463
	ClassIDSceneVisibilityState                        ClassIDType = 1154873562
	ClassIDLookAtConstraint                            ClassIDType = 1183024399
	ClassIDSpriteAtlasImporter                         ClassIDType = 1210832254
	ClassIDMultiArtifactTestImporter                   ClassIDType = 1223240404
	ClassIDGameObjectRecorder                          ClassIDType = 1268269756
	ClassIDLightingDataAssetParent                     ClassIDType = 1325145578
	ClassIDPresetManager                               ClassIDType = 1386491679
	ClassIDTestObjectWithSpecialLayoutTwo              ClassIDType = 1392443030
	ClassIDStreamingManager                            ClassIDType = 1403656975
	ClassIDLowerResBlitTexture                         ClassIDType = 1480428607
	ClassIDStreamingController                         ClassIDType = 1542919678
	ClassIDRenderPassAttachment                        ClassIDType = 1571458007
	ClassIDTestObjectVectorPairStringBool              ClassIDType = 1628831178
	ClassIDGridLayout                                  ClassIDType = 1742807556
	ClassIDAssemblyDefinitionImporter                  ClassIDType = 1766753193
	ClassIDParentConstraint                            ClassIDType = 1773428102
	ClassIDFakeComponent                               ClassIDType = 1803986026
	ClassIDPositionConstraint                          ClassIDType = 1818360608
	ClassIDRotationConstraint                          ClassIDType = 1818360609
	ClassIDScaleConstraint                             ClassIDType = 1818360610
	ClassIDTilemap                                     ClassIDType = 1839735485
	ClassIDPackageManifest                             ClassIDType = 1896753125
	ClassIDPackageManifestImporter                     ClassIDType = 1896753126
	ClassIDTerrainLayer                                ClassIDType = 1953259897
	ClassIDSpriteShapeRenderer                         ClassIDType = 1971053207
	ClassIDNativeObjectType                            ClassIDType = 1977754360
	ClassIDTestObjectWithSerializedMapStringBool       ClassIDType = 1981279845
	ClassIDSerializableManagedHost                     ClassIDType = 1995898324
	ClassIDVisualEffectAsset                           ClassIDType = 2058629509
	ClassIDVisualEffectImporter                        ClassIDType = 2058629510
	ClassIDVisualEffectResource                        ClassIDType = 2058629511
	ClassIDVisualEffectObject                          ClassIDType = 2059678085
	ClassIDVisualEffect                                ClassIDType = 2083052967
	ClassIDLocalizationAsset                           ClassIDType = 2083778819
	ClassIDScriptedImporter                            ClassIDType = 2089858483
)

var classIDNames = map[ClassIDType]string{
	ClassIDUnknownType:                                 "UnknownType",
	ClassIDObject:                                      "Object",
	ClassIDGameObject:                                  "GameObject",
	ClassIDComponent:                                   "Component",
	ClassIDLevelGameManager:                            "LevelGameManager",
	ClassIDTransform:                                   "Transform",
	ClassIDTimeManager:                                 "TimeManager",
	ClassIDGlobalGameManager:                           "GlobalGameManager",
	ClassIDBehaviour:                                   "Behaviour",
	ClassIDGameManager:                                 "GameManager",
	ClassIDAudioManager:                                "AudioManager",
	ClassIDParticleAnimator:                            "ParticleAnimator",
	ClassIDInputManager:                                "InputManager",
	ClassIDEllipsoidParticleEmitter:                    "EllipsoidParticleEmitter",
	ClassIDPipeline:                                    "Pipeline",
	ClassIDEditorExtension:                             "EditorExtension",
	ClassIDPhysics2DSettings:                           "Physics2DSettings",
	ClassIDCamera:                                      "Camera",
	ClassIDMaterial:                                    "Material",
	ClassIDMeshRenderer:                                "MeshRenderer",
	ClassIDRenderer:                                    "Renderer",
	ClassIDParticleRenderer:                            "ParticleRenderer",
	ClassIDTexture:                                     "Texture",
	ClassIDTexture2D:                                   "Texture2D",
	ClassIDOcclusionCullingSettings:                    "OcclusionCullingSettings",
	ClassIDGraphicsSettings:                            "GraphicsSettings",
	ClassIDMeshFilter:                                  "MeshFilter",
	ClassIDOcclusionPortal:                             "OcclusionPortal",
	ClassIDMesh:                                        "Mesh",
	ClassIDSkybox:                                      "Skybox",
	ClassIDQualitySettings:                             "QualitySettings",
	ClassIDShader:                                      "Shader",
	ClassIDTextAsset:                                   "TextAsset",
	ClassIDRigidbody2D:                                 "Rigidbody2D",
	ClassIDPhysics2DManager:                            "Physics2DManager",
	ClassIDCollider2D:                                  "Collider2D",
	ClassIDRigidbody:                                   "Rigidbody",
	ClassIDPhysicsManager:                              "PhysicsManager",
	ClassIDCollider:                                    "Collider",
	ClassIDJoint:                                       "Joint",
	ClassIDCircleCollider2D:                            "CircleCollider2D",
	ClassIDHingeJoint:                                  "HingeJoint",
	ClassIDPolygonCollider2D:                           "PolygonCollider2D",
	ClassIDBoxCollider2D:                               "BoxCollider2D",
	ClassIDPhysicsMaterial2D:                           "PhysicsMaterial2D",
	ClassIDMeshCollider:                                "MeshCollider",
	ClassIDBoxCollider:                                 "BoxCollider",
	ClassIDCompositeCollider2D:                         "CompositeCollider2D",
	ClassIDEdgeCollider2D:                              "EdgeCollider2D",
	ClassIDCapsuleCollider2D:                           "CapsuleCollider2D",
	ClassIDComputeShader:                               "ComputeShader",
	ClassIDAnimationClip:                               "AnimationClip",
	ClassIDConstantForce:                               "ConstantForce",
	ClassIDWorldParticleCollider:                       "WorldParticleCollider",
	ClassIDTagManager:                                  "TagManager",
	ClassIDAudioListener:                               "AudioListener",
	ClassIDAudioSource:                                 "AudioSource",
	ClassIDAudioClip:                                   "AudioClip",
	ClassIDRenderTexture:                               "RenderTexture",
	ClassIDCustomRenderTexture:                         "CustomRenderTexture",
	ClassIDMeshParticleEmitter:                         "MeshParticleEmitter",
	ClassIDParticleEmitter:                             "ParticleEmitter",
	ClassIDCubemap:                                     "Cubemap",
	ClassIDAvatar:                                      "Avatar",
	ClassIDAnimatorController:                          "AnimatorController",
	ClassIDGUILayer:                                    "GUILayer",
	ClassIDRuntimeAnimatorController:                   "RuntimeAnimatorController",
	ClassIDScriptMapper:                                "ScriptMapper",
	ClassIDAnimator:                                    "Animator",
	ClassIDTrailRenderer:                               "TrailRenderer",
	ClassIDDelayedCallManager:                          "DelayedCallManager",
	ClassIDTextMesh:                                    "TextMesh",
	ClassIDRenderSettings:                              "RenderSettings",
	ClassIDLight:                                       "Light",
	ClassIDCGProgram:                                   "CGProgram",
	ClassIDBaseAnimationTrack:                          "BaseAnimationTrack",
	ClassIDAnimation:                                   "Animation",
	ClassIDMonoBehaviour:                               "MonoBehaviour",
	ClassIDMonoScript:                                  "MonoScript",
	ClassIDMonoManager:                                 "MonoManager",
	ClassIDTexture3D:                                   "Texture3D",
	ClassIDNewAnimationTrack:                           "NewAnimationTrack",
	ClassIDProjector:                                   "Projector",
	ClassIDLineRenderer:                                "LineRenderer",
	ClassIDFlare:                                       "Flare",
	ClassIDHalo:                                        "Halo",
	ClassIDLensFlare:                                   "LensFlare",
	ClassIDFlareLayer:                                  "FlareLayer",
	ClassIDHaloLayer:                                   "HaloLayer",
	ClassIDNavMeshProjectSettings:                      "NavMeshProjectSettings",
	ClassIDHaloManager:                                 "HaloManager",
	ClassIDFont:                                        "Font",
	ClassIDPlayerSettings:                              "PlayerSettings",
	ClassIDNamedObject:                                 "NamedObject",
	ClassIDGUITexture:                                  "GUITexture",
	ClassIDGUIText:                                     "GUIText",
	ClassIDGUIElement:                                  "GUIElement",
	ClassIDPhysicMaterial:                              "PhysicMaterial",
	ClassIDSphereCollider:                              "SphereCollider",
	ClassIDCapsuleCollider:                             "CapsuleCollider",
	ClassIDSkinnedMeshRenderer:                         "SkinnedMeshRenderer",
	ClassIDFixedJoint:                                  "FixedJoint",
	ClassIDRaycastCollider:                             "RaycastCollider",
	ClassIDBuildSettings:                               "BuildSettings",
	ClassIDAssetBundle:                                 "AssetBundle",
	ClassIDCharacterController:                         "CharacterController",
	ClassIDCharacterJoint:                              "CharacterJoint",
	ClassIDSpringJoint:                                 "SpringJoint",
	ClassIDWheelCollider:                               "WheelCollider",
	ClassIDResourceManager:                             "ResourceManager",
	ClassIDNetworkView:                                 "NetworkView",
	ClassIDNetworkManager:                              "NetworkManager",
	ClassIDPreloadData:                                 "PreloadData",
	ClassIDMovieTexture:                                "MovieTexture",
	ClassIDConfigurableJoint:                           "ConfigurableJoint",
	ClassIDTerrainCollider:                             "TerrainCollider",
	ClassIDMasterServerInterface:                       "MasterServerInterface",
	ClassIDTerrainData:                                 "TerrainData",
	ClassIDLightmapSettings:                            "LightmapSettings",
	ClassIDWebCamTexture:                               "WebCamTexture",
	ClassIDEditorSettings:                              "EditorSettings",
	ClassIDInteractiveCloth:                            "InteractiveCloth",
	ClassIDClothRenderer:                               "ClothRenderer",
	ClassIDEditorUserSettings:                          "EditorUserSettings",
	ClassIDSkinnedCloth:                                "SkinnedCloth",
	ClassIDAudioReverbFilter:                           "AudioReverbFilter",
	ClassIDAudioHighPassFilter:                         "AudioHighPassFilter",
	ClassIDAudioChorusFilter:                           "AudioChorusFilter",
	ClassIDAudioReverbZone:                             "AudioReverbZone",
	ClassIDAudioEchoFilter:                             "AudioEchoFilter",
	ClassIDAudioLowPassFilter:                          "AudioLowPassFilter",
	ClassIDAudioDistortionFilter:                       "AudioDistortionFilter",
	ClassIDSparseTexture:                               "SparseTexture",
	ClassIDAudioBehaviour:                              "AudioBehaviour",
	ClassIDAudioFilter:                                 "AudioFilter",
	ClassIDWindZone:                                    "WindZone",
	ClassIDCloth:                                       "Cloth",
	ClassIDSubstanceArchive:                            "SubstanceArchive",
	ClassIDProceduralMaterial:                          "ProceduralMaterial",
	ClassIDProceduralTexture:                           "ProceduralTexture",
	ClassIDTexture2DArray:                              "Texture2DArray",
	ClassIDCubemapArray:                                "CubemapArray",
	ClassIDOffMeshLink:                                 "OffMeshLink",
	ClassIDOcclusionArea:                               "OcclusionArea",
	ClassIDTree:                                        "Tree",
	ClassIDNavMeshObsolete:                             "NavMeshObsolete",
	ClassIDNavMeshAgent:                                "NavMeshAgent",
	ClassIDNavMeshSettings:                             "NavMeshSettings",
	ClassIDLightProbesLegacy:                           "LightProbesLegacy",
	ClassIDParticleSystem:                              "ParticleSystem",
	ClassIDParticleSystemRenderer:                      "ParticleSystemRenderer",
	ClassIDShaderVariantCollection:                     "ShaderVariantCollection",
	ClassIDLODGroup:                                    "LODGroup",
	ClassIDBlendTree:                                   "BlendTree",
	ClassIDMotion:                                      "Motion",
	ClassIDNavMeshObstacle:                             "NavMeshObstacle",
	ClassIDSortingGroup:                                "SortingGroup",
	ClassIDSpriteRenderer:                              "SpriteRenderer",
	ClassIDSprite:                                      "Sprite",
	ClassIDCachedSpriteAtlas:                           "CachedSpriteAtlas",
	ClassIDReflectionProbe:                             "ReflectionProbe",
	ClassIDReflectionProbes:                            "ReflectionProbes",
	ClassIDTerrain:                                     "Terrain",
	ClassIDLightProbeGroup:                             "LightProbeGroup",
	ClassIDAnimatorOverrideController:                  "AnimatorOverrideController",
	ClassIDCanvasRenderer:                              "CanvasRenderer",
	ClassIDCanvas:                                      "Canvas",
	ClassIDRectTransform:                               "RectTransform",
	ClassIDCanvasGroup:                                 "CanvasGroup",
	ClassIDBillboardAsset:                              "BillboardAsset",
	ClassIDBillboardRenderer:                           "BillboardRenderer",
	ClassIDSpeedTreeWindAsset:                          "SpeedTreeWindAsset",
	ClassIDAnchoredJoint2D:                             "AnchoredJoint2D",
	ClassIDJoint2D:                                     "Joint2D",
	ClassIDSpringJoint2D:                               "SpringJoint2D",
	ClassIDDistanceJoint2D:                             "DistanceJoint2D",
	ClassIDHingeJoint2D:                                "HingeJoint2D",
	ClassIDSliderJoint2D:                               "SliderJoint2D",
	ClassIDWheelJoint2D:                                "WheelJoint2D",
	ClassIDClusterInputManager:                         "ClusterInputManager",
	ClassIDBaseVideoTexture:                            "BaseVideoTexture",
	ClassIDNavMeshData:                                 "NavMeshData",
	ClassIDAudioMixer:                                  "AudioMixer",
	ClassIDAudioMixerController:                        "AudioMixerController",
	ClassIDAudioMixerGroupController:                   "AudioMixerGroupController",
	ClassIDAudioMixerEffectController:                  "AudioMixerEffectController",
	ClassIDAudioMixerSnapshotController:                "AudioMixerSnapshotController",
	ClassIDPhysicsUpdateBehaviour2D:                    "PhysicsUpdateBehaviour2D",
	ClassIDConstantForce2D:                             "ConstantForce2D",
	ClassIDEffector2D:                                  "Effector2D",
	ClassIDAreaEffector2D:                              "AreaEffector2D",
	ClassIDPointEffector2D:                             "PointEffector2D",
	ClassIDPlatformEffector2D:                          "PlatformEffector2D",
	ClassIDSurfaceEffector2D:                           "SurfaceEffector2D",
	ClassIDBuoyancyEffector2D:                          "BuoyancyEffector2D",
	ClassIDRelativeJoint2D:                             "RelativeJoint2D",
	ClassIDFixedJoint2D:                                "FixedJoint2D",
	ClassIDFrictionJoint2D:                             "FrictionJoint2D",
	ClassIDTargetJoint2D:                               "TargetJoint2D",
	ClassIDLightProbes:                                 "LightProbes",
	ClassIDLightProbeProxyVolume:                       "LightProbeProxyVolume",
	ClassIDSampleClip:                                  "SampleClip",
	ClassIDAudioMixerSnapshot:                          "AudioMixerSnapshot",
	ClassIDAudioMixerGroup:                             "AudioMixerGroup",
	ClassIDNScreenBridge:                               "NScreenBridge",
	ClassIDAssetBundleManifest:                         "AssetBundleManifest",
	ClassIDUnityAdsManager:                             "UnityAdsManager",
	ClassIDRuntimeInitializeOnLoadManager:              "RuntimeInitializeOnLoadManager",
	ClassIDCloudWebServicesManager:                     "CloudWebServicesManager",
	ClassIDUnityAnalyticsManager:                       "UnityAnalyticsManager",
	ClassIDCrashReportManager:                          "CrashReportManager",
	ClassIDPerformanceReportingManager:                 "PerformanceReportingManager",
	ClassIDUnityConnectSettings:                        "UnityConnectSettings",
	ClassIDAvatarMask:                                  "AvatarMask",
	ClassIDPlayableDirector:                            "PlayableDirector",
	ClassIDVideoPlayer:                                 "VideoPlayer",
	ClassIDVideoClip:                                   "VideoClip",
	ClassIDParticleSystemForceField:                    "ParticleSystemForceField",
	ClassIDSpriteMask:                                  "SpriteMask",
	ClassIDWorldAnchor:                                 "WorldAnchor",
	ClassIDOcclusionCullingData:                        "OcclusionCullingData",
	ClassIDSmallestEditorClassID:                       "SmallestEditorClassID",
	ClassIDPrefabInstance:                              "PrefabInstance",
	ClassIDEditorExtensionImpl:                         "EditorExtensionImpl",
	ClassIDAssetImporter:                               "AssetImporter",
	ClassIDAssetDatabaseV1:                             "AssetDatabaseV1",
	ClassIDMesh3DSImporter:                             "Mesh3DSImporter",
	ClassIDTextureImporter:                             "TextureImporter",
	ClassIDShaderImporter:                              "ShaderImporter",
	ClassIDComputeShaderImporter:                       "ComputeShaderImporter",
	ClassIDAudioImporter:                               "AudioImporter",
	ClassIDHierarchyState:                              "HierarchyState",
	ClassIDGUIDSerializer:                              "GUIDSerializer",
	ClassIDAssetMetaData:                               "AssetMetaData",
	ClassIDDefaultAsset:                                "DefaultAsset",
	ClassIDDefaultImporter:                             "DefaultImporter",
	ClassIDTextScriptImporter:                          "TextScriptImporter",
	ClassIDSceneAsset:                                  "SceneAsset",
	ClassIDNativeFormatImporter:                        "NativeFormatImporter",
	ClassIDMonoImporter:                                "MonoImporter",
	ClassIDAssetServerCache:                            "AssetServerCache",
	ClassIDLibraryAssetImporter:                        "LibraryAssetImporter",
	ClassIDModelImporter:                               "ModelImporter",
	ClassIDFBXImporter:                                 "FBXImporter",
	ClassIDTrueTypeFontImporter:                        "TrueTypeFontImporter",
	ClassIDMovieImporter:                               "MovieImporter",
	ClassIDEditorBuildSettings:                         "EditorBuildSettings",
	ClassIDDDSImporter:                                 "DDSImporter",
	ClassIDInspectorExpandedState:                      "InspectorExpandedState",
	ClassIDAnnotationManager:                           "AnnotationManager",
	ClassIDPluginImporter:                              "PluginImporter",
	ClassIDEditorUserBuildSettings:                     "EditorUserBuildSettings",
	ClassIDPVRImporter:                                 "PVRImporter",
	ClassIDASTCImporter:                                "ASTCImporter",
	ClassIDKTXImporter:                                 "KTXImporter",
	ClassIDIHVImageFormatImporter:                      "IHVImageFormatImporter",
	ClassIDAnimatorStateTransition:                     "AnimatorStateTransition",
	ClassIDAnimatorState:                               "AnimatorState",
	ClassIDHumanTemplate:                               "HumanTemplate",
	ClassIDAnimatorStateMachine:                        "AnimatorStateMachine",
	ClassIDPreviewAnimationClip:                        "PreviewAnimationClip",
	ClassIDAnimatorTransition:                          "AnimatorTransition",
	ClassIDSpeedTreeImporter:                           "SpeedTreeImporter",
	ClassIDAnimatorTransitionBase:                      "AnimatorTransitionBase",
	ClassIDSubstanceImporter:                           "SubstanceImporter",
	ClassIDLightmapParameters:                          "LightmapParameters",
	ClassIDLightingDataAsset:                           "LightingDataAsset",
	ClassIDGISRaster:                                   "GISRaster",
	ClassIDGISRasterImporter:                           "GISRasterImporter",
	ClassIDCadImporter:                                 "CadImporter",
	ClassIDSketchUpImporter:                            "SketchUpImporter",
	ClassIDBuildReport:                                 "BuildReport",
	ClassIDPackedAssets:                                "PackedAssets",
	ClassIDVideoClipImporter:                           "VideoClipImporter",
	ClassIDActivationLogComponent:                      "ActivationLogComponent",
	ClassIDInt:                                         "int",
	ClassIDBool:                                        "bool",
	ClassIDFloat:                                       "float",
	ClassIDMonoObject:                                  "MonoObject",
	ClassIDCollision:                                   "Collision",
	ClassIDVector3f:                                    "Vector3f",
	ClassIDRootMotionData:                              "RootMotionData",
	ClassIDCollision2D:                                 "Collision2D",
	ClassIDAudioMixerLiveUpdateFloat:                   "AudioMixerLiveUpdateFloat",
	ClassIDAudioMixerLiveUpdateBool:                    "AudioMixerLiveUpdateBool",
	ClassIDPolygon2D:                                   "Polygon2D",
	ClassIDVoid:                                        "void",
	ClassIDTilemapCollider2D:                           "TilemapCollider2D",
	ClassIDAssetImporterLog:                            "AssetImporterLog",
	ClassIDVFXRenderer:                                 "VFXRenderer",
	ClassIDSerializableManagedRefTestClass:             "SerializableManagedRefTestClass",
	ClassIDGrid:                                        "Grid",
	ClassIDScenesUsingAssets:                           "ScenesUsingAssets",
	ClassIDArticulationBody:                            "ArticulationBody",
	ClassIDPreset:                                      "Preset",
	ClassIDEmptyObject:                                 "EmptyObject",
	ClassIDIConstraint:                                 "IConstraint",
	ClassIDTestObjectWithSpecialLayoutOne:              "TestObjectWithSpecialLayoutOne",
	ClassIDAssemblyDefinitionReferenceImporter:         "AssemblyDefinitionReferenceImporter",
	ClassIDSiblingDerived:                              "SiblingDerived",
	ClassIDTestObjectWithSerializedMapStringNonAligned: "TestObjectWithSerializedMapStringNonAlignedStruct",
	ClassIDSubDerived:                                  "SubDerived",
	ClassIDAssetImportInProgressProxy:                  "AssetImportInProgressProxy",
	ClassIDPluginBuildInfo:                             "PluginBuildInfo",
	ClassIDEditorProjectAccess:                         "EditorProjectAccess",
	ClassIDPrefabImporter:                              "PrefabImporter",
	ClassIDTestObjectWithSerializedArray:               "TestObjectWithSerializedArray",
	ClassIDTestObjectWithSerializedAnimationCurve:      "TestObjectWithSerializedAnimationCurve",
	ClassIDTilemapRenderer:                             "TilemapRenderer",
	ClassIDScriptableCamera:                            "ScriptableCamera",
	ClassIDSpriteAtlasAsset:                            "SpriteAtlasAsset",
	ClassIDSpriteAtlasDatabase:                         "SpriteAtlasDatabase",
	ClassIDAudioBuildInfo:                              "AudioBuildInfo",
	ClassIDCachedSpriteAtlasRuntimeData:                "CachedSpriteAtlasRuntimeData",
	ClassIDRendererFake:                                "RendererFake",
	ClassIDAssemblyDefinitionReferenceAsset:            "AssemblyDefinitionReferenceAsset",
	ClassIDBuiltAssetBundleInfoSet:                     "BuiltAssetBundleInfoSet",
	ClassIDSpriteAtlas:                                 "SpriteAtlas",
	ClassIDRayTracingShaderImporter:                    "RayTracingShaderImporter",
	ClassIDRayTracingShader:                            "RayTracingShader",
	ClassIDLightingSettings:                            "LightingSettings",
	ClassIDPlatformModuleSetup:                         "PlatformModuleSetup",
	ClassIDVersionControlSettings:                      "VersionControlSettings",
	ClassIDAimConstraint:                               "AimConstraint",
	ClassIDVFXManager:                                  "VFXManager",
	ClassIDVisualEffectSubgraph:                        "VisualEffectSubgraph",
	ClassIDVisualEffectSubgraphOperator:                "VisualEffectSubgraphOperator",
	ClassIDVisualEffectSubgraphBlock:                   "VisualEffectSubgraphBlock",
	ClassIDLocalizationImporter:                        "LocalizationImporter",
	ClassIDDerived:                                     "Derived",
	ClassIDPropertyModificationsTargetTestObject:       "PropertyModificationsTargetTestObject",
	ClassIDReferencesArtifactGenerator:                 "ReferencesArtifactGenerator",
	ClassIDAssemblyDefinitionAsset:                     "AssemblyDefinitionAsset",
	ClassIDSceneVisibilityState:                        "SceneVisibilityState",
	ClassIDLookAtConstraint:                            "LookAtConstraint",
	ClassIDSpriteAtlasImporter:                         "SpriteAtlasImporter",
	ClassIDMultiArtifactTestImporter:                   "MultiArtifactTestImporter",
	ClassIDGameObjectRecorder:                          "GameObjectRecorder",
	ClassIDLightingDataAssetParent:                     "LightingDataAssetParent",
	ClassIDPresetManager:                               "PresetManager",
	ClassIDTestObjectWithSpecialLayoutTwo:              "TestObjectWithSpecialLayoutTwo",
	ClassIDStreamingManager:                            "StreamingManager",
	ClassIDLowerResBlitTexture:                         "LowerResBlitTexture",
	ClassIDStreamingController:                         "StreamingController",
	ClassIDRenderPassAttachment:                        "RenderPassAttachment",
	ClassIDTestObjectVectorPairStringBool:              "TestObjectVectorPairStringBool",
	ClassIDGridLayout:                                  "GridLayout",
	ClassIDAssemblyDefinitionImporter:                  "AssemblyDefinitionImporter",
	ClassIDParentConstraint:                            "ParentConstraint",
	ClassIDFakeComponent:                               "FakeComponent",
	ClassIDPositionConstraint:                          "PositionConstraint",
	ClassIDRotationConstraint:                          "RotationConstraint",
	ClassIDScaleConstraint:                             "ScaleConstraint",
	ClassIDTilemap:                                     "Tilemap",
	ClassIDPackageManifest:                             "PackageManifest",
	ClassIDPackageManifestImporter:                     "PackageManifestImporter",
	ClassIDTerrainLayer:                                "TerrainLayer",
	ClassIDSpriteShapeRenderer:                         "SpriteShapeRenderer",
	ClassIDNativeObjectType:                            "NativeObjectType",
	ClassIDTestObjectWithSerializedMapStringBool:       "TestObjectWithSerializedMapStringBool",
	ClassIDSerializableManagedHost:                     "SerializableManagedHost",
	ClassIDVisualEffectAsset:                           "VisualEffectAsset",
	ClassIDVisualEffectImporter:                        "VisualEffectImporter",
	ClassIDVisualEffectResource:                        "VisualEffectResource",
	ClassIDVisualEffectObject:                          "VisualEffectObject",
	ClassIDVisualEffect:                                "VisualEffect",
	ClassIDLocalizationAsset:                           "LocalizationAsset",
	ClassIDScriptedImporter:                            "ScriptedImporter",
}

// String returns the human-readable Unity ClassID name.
func (c ClassIDType) String() string {
	if name, ok := classIDNames[c]; ok {
		return name
	}
	return fmt.Sprintf("ClassID(%d)", int32(c))
}

// CommonStrings maps Unity TypeTree common string buffer offsets (bit 31 set) to their canonical strings.
// Matches AssetRipper's CommonString.StringBuffer (including Unity 2022+ and Unity 6 entries).
var CommonStrings = map[uint32]string{
	0:    "AABB",
	5:    "AnimationClip",
	19:   "AnimationCurve",
	34:   "AnimationState",
	49:   "Array",
	55:   "Base",
	60:   "BitField",
	69:   "bitset",
	76:   "bool",
	81:   "char",
	86:   "ColorRGBA",
	96:   "Component",
	106:  "data",
	111:  "deque",
	117:  "double",
	124:  "dynamic_array",
	138:  "FastPropertyName",
	155:  "first",
	161:  "float",
	167:  "Font",
	172:  "GameObject",
	183:  "Generic Mono",
	196:  "GradientNEW",
	208:  "GUID",
	213:  "GUIStyle",
	222:  "int",
	226:  "list",
	231:  "long long",
	241:  "map",
	245:  "Matrix4x4f",
	256:  "MdFour",
	263:  "MonoBehaviour",
	277:  "MonoScript",
	288:  "m_ByteSize",
	299:  "m_Curve",
	307:  "m_EditorClassIdentifier",
	331:  "m_EditorHideFlags",
	349:  "m_Enabled",
	359:  "m_ExtensionPtr",
	374:  "m_GameObject",
	387:  "m_Index",
	395:  "m_IsArray",
	405:  "m_IsStatic",
	416:  "m_MetaFlag",
	427:  "m_Name",
	434:  "m_ObjectHideFlags",
	452:  "m_PrefabInternal",
	469:  "m_PrefabParentObject",
	490:  "m_Script",
	499:  "m_StaticEditorFlags",
	519:  "m_Type",
	526:  "m_Version",
	536:  "Object",
	543:  "pair",
	548:  "PPtr<Component>",
	564:  "PPtr<GameObject>",
	581:  "PPtr<Material>",
	596:  "PPtr<MonoBehaviour>",
	616:  "PPtr<MonoScript>",
	633:  "PPtr<Object>",
	646:  "PPtr<Prefab>",
	659:  "PPtr<Sprite>",
	672:  "PPtr<TextAsset>",
	688:  "PPtr<Texture>",
	702:  "PPtr<Texture2D>",
	718:  "PPtr<Transform>",
	734:  "Prefab",
	741:  "Quaternionf",
	753:  "Rectf",
	759:  "RectInt",
	767:  "RectOffset",
	778:  "second",
	785:  "set",
	789:  "short",
	795:  "size",
	800:  "SInt16",
	807:  "SInt32",
	814:  "SInt64",
	821:  "SInt8",
	827:  "staticvector",
	840:  "string",
	847:  "TextAsset",
	857:  "TextMesh",
	866:  "Texture",
	874:  "Texture2D",
	884:  "Transform",
	894:  "TypelessData",
	907:  "UInt16",
	914:  "UInt32",
	921:  "UInt64",
	928:  "UInt8",
	934:  "unsigned int",
	947:  "unsigned long long",
	966:  "unsigned short",
	981:  "vector",
	988:  "Vector2f",
	997:  "Vector3f",
	1006: "Vector4f",
	1015: "m_ScriptingClassIdentifier",
	1042: "Gradient",
	1051: "Type*",
	1057: "int2_storage",
	1070: "int3_storage",
	1083: "BoundsInt",
	1093: "m_CorrespondingSourceObject",
	1121: "m_PrefabInstance",
	1138: "m_PrefabAsset",
	1152: "FileSize",
	1161: "Hash128",
	1169: "RenderingLayerMask",
	1188: "fixed_array",
	1200: "EntityId",
	1209: "LoadableReference",
}
