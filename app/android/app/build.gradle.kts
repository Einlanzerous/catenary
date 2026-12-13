import java.util.Properties

plugins {
    id("com.android.application")
    // The Flutter Gradle Plugin must be applied after the Android and Kotlin Gradle plugins.
    id("dev.flutter.flutter-gradle-plugin")
}

// Push (CANT-52). `google-services.json` names the Firebase project and is not
// committed. Without it the app builds and runs, and push is off.
if (file("google-services.json").exists()) {
    apply(plugin = "com.google.gms.google-services")
}

// The upload key (CANT-54): android/key.properties, gitignored, written by
// .github/workflows/mobile-release.yml from repository secrets, or by hand
// (android/RELEASE.md). Debug and profile builds never read it. A release
// build without it fails, so nothing signed with the debug key passes for a
// release.
val keyProperties = Properties().apply {
    val file = rootProject.file("key.properties")
    if (file.exists()) file.inputStream().use { load(it) }
}
val missingSigningKeys =
    listOf("storeFile", "storePassword", "keyAlias", "keyPassword")
        .filter { keyProperties.getProperty(it).isNullOrBlank() }

android {
    namespace = "dev.dodson.catenary"
    compileSdk = flutter.compileSdkVersion
    ndkVersion = flutter.ndkVersion

    compileOptions {
        // flutter_local_notifications requires it.
        isCoreLibraryDesugaringEnabled = true
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    defaultConfig {
        applicationId = "dev.dodson.catenary"
        minSdk = flutter.minSdkVersion
        targetSdk = flutter.targetSdkVersion
        versionCode = flutter.versionCode
        versionName = flutter.versionName
        manifestPlaceholders["appLabel"] = "Catenary"
    }

    signingConfigs {
        if (missingSigningKeys.isEmpty()) {
            create("release") {
                storeFile = file(keyProperties.getProperty("storeFile"))
                storePassword = keyProperties.getProperty("storePassword")
                keyAlias = keyProperties.getProperty("keyAlias")
                keyPassword = keyProperties.getProperty("keyPassword")
            }
        }
    }

    buildTypes {
        // Its own application id, as the estate's other Flutter apps do: a
        // debug build installs beside a released one instead of replacing it,
        // and never shares its journal or its credential.
        debug {
            applicationIdSuffix = ".dev"
            manifestPlaceholders["appLabel"] = "Catenary dev"
        }
        release {
            // R8 is off explicitly — AGP 9 defaults it on for release, and
            // that is its own change with its own device launch (ARGY-114).
            signingConfig = signingConfigs.findByName("release")
            isMinifyEnabled = false
            isShrinkResources = false
        }
    }
}

kotlin {
    compilerOptions {
        jvmTarget = org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17
    }
}

flutter {
    source = "../.."
}

dependencies {
    coreLibraryDesugaring("com.android.tools:desugar_jdk_libs:2.1.4")
}

tasks.configureEach {
    if (name == "preReleaseBuild" && missingSigningKeys.isNotEmpty()) {
        doFirst {
            throw GradleException(
                "Release signing is not configured: android/key.properties lacks " +
                    missingSigningKeys.joinToString() + ". See app/android/RELEASE.md.",
            )
        }
    }
}
