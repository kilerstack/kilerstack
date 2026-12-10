import 'dart:convert';

/// A user of a project. [raw] holds the full JSON of the server.
class User {
  User(this.raw);

  factory User.fromJson(Map<String, dynamic> json) => User(json);

  final Map<String, dynamic> raw;

  String get id => raw['id'] as String;
  String? get aud => raw['aud'] as String?;
  String? get role => raw['role'] as String?;
  String? get email => raw['email'] as String?;
  String? get phone => raw['phone'] as String?;
  String? get emailConfirmedAt => raw['email_confirmed_at'] as String?;
  String? get confirmedAt => raw['confirmed_at'] as String?;
  String? get createdAt => raw['created_at'] as String?;
  String? get lastSignInAt => raw['last_sign_in_at'] as String?;
  bool get isAnonymous => raw['is_anonymous'] == true;
  Map<String, dynamic> get appMetadata =>
      (raw['app_metadata'] as Map?)?.cast<String, dynamic>() ?? const {};
  Map<String, dynamic> get userMetadata =>
      (raw['user_metadata'] as Map?)?.cast<String, dynamic>() ?? const {};
  List<Map<String, dynamic>> get identities =>
      (raw['identities'] as List?)?.cast<Map<String, dynamic>>() ?? const [];
  List<Map<String, dynamic>> get factors =>
      (raw['factors'] as List?)?.cast<Map<String, dynamic>>() ?? const [];

  Map<String, dynamic> toJson() => raw;

  @override
  String toString() => 'User(id: $id, email: $email)';
}

/// A signed-in session.
class Session {
  Session({
    required this.accessToken,
    required this.refreshToken,
    required this.expiresIn,
    required this.expiresAt,
    required this.user,
    this.tokenType = 'bearer',
  });

  factory Session.fromJson(Map<String, dynamic> json, {DateTime? now}) {
    final expiresIn = (json['expires_in'] as num?)?.toInt();
    var expiresAt = (json['expires_at'] as num?)?.toInt();
    expiresAt ??= expiresIn == null
        ? jwtExpiry(json['access_token'] as String)
        : ((now ?? DateTime.now()).millisecondsSinceEpoch ~/ 1000) + expiresIn;
    return Session(
      accessToken: json['access_token'] as String,
      refreshToken: (json['refresh_token'] as String?) ?? '',
      expiresIn: expiresIn ?? 0,
      expiresAt: expiresAt ?? 0,
      tokenType: (json['token_type'] as String?) ?? 'bearer',
      user: User.fromJson((json['user'] as Map).cast<String, dynamic>()),
    );
  }

  final String accessToken;
  final String refreshToken;

  /// Lifetime in seconds at the time the token was issued.
  final int expiresIn;

  /// Expiry as Unix seconds.
  final int expiresAt;
  final String tokenType;
  final User user;

  /// True when the access token expires in less than [margin].
  bool isExpiring({Duration margin = Duration.zero, DateTime? now}) {
    final t = (now ?? DateTime.now()).millisecondsSinceEpoch ~/ 1000;
    return expiresAt - margin.inSeconds <= t;
  }

  Session copyWith({User? user}) => Session(
        accessToken: accessToken,
        refreshToken: refreshToken,
        expiresIn: expiresIn,
        expiresAt: expiresAt,
        tokenType: tokenType,
        user: user ?? this.user,
      );

  Map<String, dynamic> toJson() => {
        'access_token': accessToken,
        'refresh_token': refreshToken,
        'expires_in': expiresIn,
        'expires_at': expiresAt,
        'token_type': tokenType,
        'user': user.toJson(),
      };

  /// Never prints the tokens.
  @override
  String toString() => 'Session(user: ${user.id}, expiresAt: $expiresAt)';
}

/// The answer of sign-up, sign-in and verify calls.
class AuthResponse {
  const AuthResponse({this.user, this.session});

  /// The user. With e-mail confirmation on, a sign-up has a user and no session.
  final User? user;
  final Session? session;
}

/// The events of [AuthClient.onAuthStateChange].
enum AuthChangeEvent {
  initialSession,
  signedIn,
  signedOut,
  tokenRefreshed,
  userUpdated,
  passwordRecovery,
}

/// One change of the auth state.
class AuthState {
  const AuthState(this.event, this.session);

  final AuthChangeEvent event;
  final Session? session;

  @override
  String toString() => 'AuthState($event)';
}

/// The social providers the server can offer. Any other string works too.
class OAuthProvider {
  const OAuthProvider._();
  static const google = 'google';
  static const apple = 'apple';
  static const github = 'github';
  static const gitlab = 'gitlab';
  static const bitbucket = 'bitbucket';
  static const azure = 'azure';
  static const discord = 'discord';
  static const facebook = 'facebook';
  static const twitter = 'twitter';
  static const slack = 'slack';
  static const spotify = 'spotify';
  static const twitch = 'twitch';
  static const linkedin = 'linkedin_oidc';
  static const keycloak = 'keycloak';
  static const notion = 'notion';
  static const zoom = 'zoom';
}

/// What `verifyOtp` checks.
enum OtpType {
  signup,
  invite,
  magiclink,
  recovery,
  emailChange,
  sms,
  phoneChange,
  email,
}

String otpTypeName(OtpType t) => switch (t) {
      OtpType.emailChange => 'email_change',
      OtpType.phoneChange => 'phone_change',
      _ => t.name,
    };

/// Where `signOut` ends sessions.
enum SignOutScope { global, local, others }

/// The URL of a social sign-in, to open in a browser.
class OAuthResponse {
  const OAuthResponse(this.provider, this.url);

  final String provider;
  final Uri url;
}

/// Read the expiry (Unix seconds) of a JWT. Returns `null` when unreadable.
int? jwtExpiry(String jwt) => (jwtClaims(jwt)?['exp'] as num?)?.toInt();

/// Decode the payload of a JWT without checking the signature.
Map<String, dynamic>? jwtClaims(String jwt) {
  final parts = jwt.split('.');
  if (parts.length != 3) return null;
  try {
    final json = utf8.decode(base64Url.decode(base64Url.normalize(parts[1])));
    return (jsonDecode(json) as Map).cast<String, dynamic>();
  } catch (_) {
    return null;
  }
}
