// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "HogeUI",
    platforms: [.iOS(.v17)],
    products: [.library(name: "HogeUI", targets: ["HogeUI"])],
    dependencies: [.package(path: "../HogeC")],
    targets: [.target(name: "HogeUI", dependencies: ["HogeC"])]
)
