// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaAssistant",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [
        .library(name: "PersonaAssistant", targets: ["PersonaAssistant"]),
        .library(name: "PersonaAssistantUI", targets: ["PersonaAssistantUI"]),
    ],
    dependencies: [.package(path: "../PersonaDesign")],
    targets: [
        .target(name: "PersonaAssistant"),
        .target(name: "PersonaAssistantUI", dependencies: [
            "PersonaAssistant",
            .product(name: "PersonaDesign", package: "PersonaDesign"),
        ]),
        .testTarget(name: "PersonaAssistantTests", dependencies: ["PersonaAssistant"]),
        .testTarget(name: "PersonaAssistantUITests", dependencies: ["PersonaAssistantUI", "PersonaAssistant"]),
    ]
)
