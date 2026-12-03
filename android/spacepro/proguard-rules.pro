# Keep PICO Spatial SDK entry points and Kotlinx Serialization wire contracts in release builds.
-dontobfuscate
-keepattributes SourceFile,LineNumberTable,InnerClasses,EnclosingMethod,Signature,RuntimeVisibleAnnotations

-keep class persona.spacepro.platform.** { *; }
-keep class com.pico.spatial.** { *; }
-keep class persona.core.contracts.** { *; }
-keep class persona.core.hub.** { *; }
-keep class persona.core.demo.** { *; }
-keep class * extends java.lang.Throwable { *; }

# Ktor 3.6.2's optional JVM debugger probe catches missing JMX classes and returns false on Android.
-dontwarn java.lang.management.ManagementFactory
-dontwarn java.lang.management.RuntimeMXBean
