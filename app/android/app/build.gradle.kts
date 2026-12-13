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

    buildTypes {
        // Its own application id, as the estate's other Flutter apps do: a
        // debug build installs beside a released one instead of replacing it,
        // and never shares its journal or its credential.
        debug {
            applicationIdSuffix = ".dev"
            manifestPlaceholders["appLabel"] = "Catenary dev"
        }
        release {
            // Signed with the debug key until a release lane exists; nothing
            // ships from here yet. R8 is off explicitly — AGP 9 defaults it on
            // for release, and that is its own change with its own device
            // launch (ARGY-114).
            signingConfig = signingConfigs.getByName("debug")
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
