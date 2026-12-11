// RelayMesh Agent for Android（#355 阶段 1）。构建入口：bash scripts/android/build-apk.sh
//
// 构建依赖（Q317 批准）：Gradle（wrapper 固定 8.7 并校验摘要）、Android Gradle Plugin、Kotlin 插件；
// 运行时没有任何第三方库（只有 Kotlin 标准库）；测试只用 JUnit。依赖来源只有 Google Maven 与 Maven Central。
pluginManagement {
    repositories {
        google {
            content {
                includeGroupByRegex("com\\.android.*")
                includeGroupByRegex("com\\.google.*")
                includeGroupByRegex("androidx.*")
            }
        }
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        google()
        mavenCentral()
    }
}

rootProject.name = "relaymesh-agent-android"
include(":app")
