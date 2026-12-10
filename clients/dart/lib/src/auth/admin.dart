import 'auth_client.dart';
import 'models.dart';

/// Fields of a user that an admin can set.
class AdminUserAttributes {
  const AdminUserAttributes({
    this.email,
    this.phone,
    this.password,
    this.emailConfirm,
    this.phoneConfirm,
    this.userMetadata,
    this.appMetadata,
    this.banDuration,
  });

  final String? email;
  final String? phone;
  final String? password;
  final bool? emailConfirm;
  final bool? phoneConfirm;
  final Map<String, dynamic>? userMetadata;
  final Map<String, dynamic>? appMetadata;

  /// For example `24h`, or `none` to lift a ban.
  final String? banDuration;

  Map<String, dynamic> toJson() => {
        if (email != null) 'email': email,
        if (phone != null) 'phone': phone,
        if (password != null) 'password': password,
        if (emailConfirm != null) 'email_confirm': emailConfirm,
        if (phoneConfirm != null) 'phone_confirm': phoneConfirm,
        if (userMetadata != null) 'user_metadata': userMetadata,
        if (appMetadata != null) 'app_metadata': appMetadata,
        if (banDuration != null) 'ban_duration': banDuration,
      };
}

/// The kinds of link `generateLink` makes.
enum GenerateLinkType {
  signup,
  invite,
  magiclink,
  recovery,
  emailChangeCurrent,
  emailChangeNew
}

String _linkType(GenerateLinkType t) => switch (t) {
      GenerateLinkType.emailChangeCurrent => 'email_change_current',
      GenerateLinkType.emailChangeNew => 'email_change_new',
      _ => t.name,
    };

/// The answer of `generateLink`.
class GeneratedLink {
  const GeneratedLink(
      {required this.actionLink,
      required this.emailOtp,
      required this.hashedToken,
      required this.user});

  final String actionLink;
  final String emailOtp;
  final String hashedToken;
  final User user;
}

/// The admin API of Auth. It needs the service_role key.
/// Use it on a server, never in an app.
class AdminAuthClient {
  AdminAuthClient(this._auth);

  final AuthClient _auth;

  Future<Object?> _f(String m, String p,
          {Map<String, Object?>? query, Object? body}) =>
      _auth.fetch(m, p, query: query, body: body, useKey: true);

  Future<List<User>> listUsers({int page = 1, int perPage = 50}) async {
    final res = await _f('GET', '/admin/users',
        query: {'page': page, 'per_page': perPage}) as Map;
    return ((res['users'] as List?) ?? const [])
        .map((e) => User.fromJson((e as Map).cast<String, dynamic>()))
        .toList();
  }

  Future<User> getUserById(String id) async => User.fromJson(
      ((await _f('GET', '/admin/users/$id')) as Map).cast<String, dynamic>());

  Future<User> createUser(AdminUserAttributes attributes) async =>
      User.fromJson(
          ((await _f('POST', '/admin/users', body: attributes.toJson())) as Map)
              .cast<String, dynamic>());

  Future<User> updateUserById(
          String id, AdminUserAttributes attributes) async =>
      User.fromJson(
          ((await _f('PUT', '/admin/users/$id', body: attributes.toJson()))
                  as Map)
              .cast<String, dynamic>());

  Future<void> deleteUser(String id, {bool shouldSoftDelete = false}) async {
    await _f('DELETE', '/admin/users/$id',
        body: {'should_soft_delete': shouldSoftDelete});
  }

  /// Send an invitation mail.
  Future<User> inviteUserByEmail(String email,
          {Map<String, dynamic>? data, String? redirectTo}) async =>
      User.fromJson(((await _f('POST', '/invite',
              query: {'redirect_to': redirectTo},
              body: {'email': email, if (data != null) 'data': data})) as Map)
          .cast<String, dynamic>());

  /// Make a link and send no mail.
  Future<GeneratedLink> generateLink({
    required GenerateLinkType type,
    required String email,
    String? password,
    String? newEmail,
    String? redirectTo,
    Map<String, dynamic>? data,
  }) async {
    final res = await _f('POST', '/admin/generate_link', body: {
      'type': _linkType(type),
      'email': email,
      if (password != null) 'password': password,
      if (newEmail != null) 'new_email': newEmail,
      if (data != null) 'data': data,
      if (redirectTo != null) 'redirect_to': redirectTo,
    }) as Map;
    final m = res.cast<String, dynamic>();
    return GeneratedLink(
      actionLink: m['action_link'] as String? ?? '',
      emailOtp: m['email_otp'] as String? ?? '',
      hashedToken: m['hashed_token'] as String? ?? '',
      user: User.fromJson(m),
    );
  }
}
