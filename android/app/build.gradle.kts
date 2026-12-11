plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

// 构建参数（scripts/android/build-apk.sh 传入）：
//   -PrmAbis=arm64-v8a,x86_64   打进 APK 的 ABI；默认只有 arm64-v8a（x86_64 仅为模拟器）。库本身由 scripts/android/build-agent-lib.sh 先编好放进 jniLibs。
//   -PrmVersion=2.2.0-dev…      versionName；-PrmVersionCode=N  versionCode。
val rmAbis = (findProperty("rmAbis") as String? ?: "arm64-v8a").split(",").map { it.trim() }.filter { it.isNotEmpty() }
val rmVersion = findProperty("rmVersion") as String? ?: "0.0.0-dev"
val rmVersionCode = (findProperty("rmVersionCode") as String?)?.toInt() ?: 1

android {
    namespace = "io.relaymesh.agent"
    compileSdk = 34

    defaultConfig {
        applicationId = "io.relaymesh.agent"
        minSdk = 26 // 与 scripts/android/build-agent-lib.sh 的 API 级别一致：链接时只用 26 以内的 bionic 符号
        targetSdk = 34
        versionCode = rmVersionCode
        versionName = rmVersion
        ndk { abiFilters += rmAbis }
    }

    buildFeatures {
        buildConfig = true // 设置页显示 App 版本（BuildConfig.VERSION_NAME）
    }

    buildTypes {
        release {
            // 不开混淆：JNI 的类名 / 方法名（AgentNative）不能被改写。发布签名在后续阶段由环境变量提供，不进仓库。
            isMinifyEnabled = false
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }

    packaging {
        jniLibs {
            // #372 阶段 2：特权宿主的可执行文件 libagentexec.so 必须在安装时被解到 nativeLibraryDir
            // （系统才会给它可执行权限，特权通道也才有一个真实文件可以复制到 /data/local/tmp 下执行）。
            // minSdk ≥ 23 时 AGP 默认不解压、直接从 APK 内存映射，所以要显式回到传统打包（合并后的清单带 extractNativeLibs=true）。
            // 代价：安装后每个原生库多占一份解压后的空间；两个库都是 Go 产物，各约 10 MB。
            useLegacyPackaging = true
            // Go 的产物构建时已 -s -w；不依赖 NDK 的 strip 工具，Gradle 构建因此不需要 NDK。
            keepDebugSymbols += "**/*.so"
        }
    }

    sourceSets {
        // Go 与 Kotlin 共用同一份「状态 / 配置」样例：Go 的测试保证样例就是它真实的输出，Kotlin 的测试保证解析器吃得下。
        getByName("test") {
            resources.srcDir("../../internal/agent/mobile/testdata")
        }
    }
}

dependencies {
    // 运行时没有第三方库；Kotlin 标准库由插件自动加入。
    testImplementation("junit:junit:4.13.2")
}
